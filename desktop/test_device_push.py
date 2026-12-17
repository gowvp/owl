"""Check Webhook feedback while requests are in flight and after completion."""
import shutil
import unittest
from pathlib import Path

try:
    from playwright.sync_api import sync_playwright
except ImportError:
    sync_playwright = None


@unittest.skipUnless(sync_playwright and shutil.which("chromium"), "requires Playwright and Chromium")
class DevicePushTest(unittest.TestCase):
    def test_stable_form_during_save_and_test(self):
        script = Path(__file__).resolve().parents[1] / "internal/webui/device-push.js"
        with sync_playwright() as pw:
            browser = pw.chromium.launch(executable_path=shutil.which("chromium"))
            page = browser.new_page()
            page.set_default_timeout(3000)
            page.route("http://owl.test/", lambda route: route.fulfill(
                content_type="text/html; charset=utf-8", body="<nav>账户设置 收流配置<button>关于OWL</button></nav><div></div>"))
            page.goto("http://owl.test/")
            page.evaluate("""() => {
                const bot = {url:'********', secret:''};
                const config = {online:false,offline:false,wecom:bot,dingtalk:bot,feishu:bot};
                window.count = 0;
                window.fetch = (path, options) => {
                    if (options.method === 'GET') return Promise.resolve(Response.json(config));
                    window.count++;
                    return new Promise(resolve => {
                        window.finish = () => resolve(Response.json(options.body ? JSON.parse(options.body) : {}));
                    });
                };
            }""")
            page.add_script_tag(path=script)
            page.click("#owl-push-nav")
            panel = page.locator("#owl-device-push")
            panel.locator('[name=online]').check()
            form = panel.locator("fieldset")
            for i, (action, feedback) in enumerate([("save", "已保存，立即生效"), ("test", "测试消息已发送")], 1):
                button = panel.locator("." + action)
                before = form.bounding_box()
                immediate = page.evaluate("""action => {
                    const button = document.querySelector('#owl-device-push .' + action);
                    button.click();
                    button.click();
                    return document.querySelector("#owl-device-push output").textContent;
                }""", action)
                self.assertEqual(page.evaluate("count"), i)
                self.assertEqual(form.bounding_box(), before)
                for item in (form, button, panel.locator(".bots button").first):
                    self.assertEqual(item.evaluate("e => getComputedStyle(e).opacity"), "1")
                if action == "test":
                    panel.get_by_text("正在发送…").wait_for()
                else:
                    self.assertEqual(immediate, "保存后可测试")
                page.evaluate("finish()")
                panel.get_by_text(feedback, exact=True).wait_for()
                self.assertEqual(form.bounding_box(), before)
            browser.close()
