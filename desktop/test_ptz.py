"""Desktop WebView regression. Run with python -m unittest desktop.test_ptz."""
import json
import shutil
import unittest
from pathlib import Path

try:
    from playwright.sync_api import sync_playwright
except ImportError:
    sync_playwright = None


@unittest.skipUnless(sync_playwright and shutil.which("chromium"), "requires Playwright and Chromium")
class PTZTest(unittest.TestCase):
    def test_channel_and_tab_lifecycle(self):
        frontend = Path(__file__).parent / "frontend"
        css = json.dumps((frontend / "ptz.css").read_text(encoding="utf-8"))
        js = (frontend / "ptz.js").read_text(encoding="utf-8")
        with sync_playwright() as pw:
            browser = pw.chromium.launch(executable_path=shutil.which("chromium"))
            page = browser.new_page()
            page.set_default_timeout(3000)
            page.set_content("""
                <div role="dialog" data-state="open">
                  <video></video><input readonly value="stream">
                  <div role="tabpanel" id="tabs-content-device" data-state="active">设备属性</div>
                  <div role="tabpanel" id="tabs-content-ptz" data-state="inactive" hidden>
                    <div id="original">原有云台</div>
                  </div>
                </div>
            """)
            page.evaluate("""() => {
                window.calls = [];
                window.streams = new Map([["stream", {_channel:"ch1"}],["other",{_channel:"ch2"}]]);
                window.fetch = (url, opts) => {
                    calls.push([url, opts.body ? JSON.parse(opts.body) : null]);
                    return Promise.resolve(Response.json({items:[{id:"7", name:"入口"}]}));
                };
            }""")
            page.add_script_tag(content=f"""(() => {{
                const localStorage = {{ getItem: () => 'test' }};
                const ptzCSS = {css};
                {js}
            }})()""")
            panel = page.locator(".owl-desktop-ptz")
            self.assertEqual(panel.count(), 0)
            self.assertEqual(page.evaluate("calls"), [])
            tab = page.locator("#tabs-content-ptz")
            tab.evaluate("t=>{t.hidden=false;t.dataset.state='active'}")
            panel.locator(".name").filter(has_text="入口").wait_for()
            self.assertFalse(page.locator("#original").is_visible())
            panel.get_by_text("调用", exact=True).click()
            self.assertEqual(page.evaluate("calls.at(-1)"), [
                "/channels/ch1/ptz/advanced", {"action": "preset", "operation": "goto", "id": 7}
            ])
            panel.get_by_title("近焦").focus()
            page.keyboard.down("Space")
            page.locator("input[readonly]").evaluate("i=>i.value='other'")
            page.wait_for_function("calls.at(-1)[0]==='/channels/ch2/ptz/presets'")
            self.assertEqual(page.evaluate("calls.at(-2)"), [
                "/channels/ch1/ptz/advanced", {"action": "focus", "operation": "stop"}
            ])
            page.keyboard.up("Space")
            panel.get_by_title("右上", exact=True).focus()
            page.keyboard.down("Space")
            tab.evaluate("t=>{t.hidden=true;t.dataset.state='inactive'}")
            panel.wait_for(state="detached")
            self.assertEqual(page.evaluate("calls.at(-1)"), [
                "/channels/ch2/ptz/advanced", {"action": "stop"}
            ])
            self.assertTrue(page.get_by_text("设备属性").is_visible())
            page.evaluate("""() => {
              document.querySelector('input[readonly]').value='nonGB';
              streams.set('nonGB',{_channel:'rtsp123'});
            }""")
            tab.evaluate("t=>{t.hidden=false;t.dataset.state='active'}")
            self.assertTrue(page.locator("#original").is_visible())
            self.assertEqual(panel.count(), 0)
            browser.close()
