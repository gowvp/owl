"""Run against the unmodified gb28181_web release using OWL_TEST_WWW=/path/to/www."""
import os
import shutil
import unittest
from pathlib import Path
from urllib.parse import urlsplit

try:
    from playwright.sync_api import sync_playwright
except ImportError:
    sync_playwright = None


@unittest.skipUnless(sync_playwright and shutil.which("chromium") and os.getenv("OWL_TEST_WWW"),
                     "requires Chromium, Playwright and OWL_TEST_WWW")
class LiveDrawerTest(unittest.TestCase):
    def test_restart_and_switch_in_release(self):
        www = Path(os.environ["OWL_TEST_WWW"]).resolve()
        frontend = Path(__file__).parent / "frontend"
        device = dict(id="dev1", device_id="34020000001110000001", type="GB28181",
                      ext={"name": "国标设备"}, is_online=True)
        channel = dict(device, id="ch1", did="dev1", channel_id="34020000001320000001",
                       name="东门摄像机", ptztype=1)
        # The two stream numbers deliberately resolve to identical URLs.
        stream = {"webrtc": "webrtc://owl.test/live/ch1", "ws-flv": "ws://owl.test/live.flv",
                  "rtsp": "rtsp://owl.test/live", "rtmp": "rtmp://owl.test/live"}
        posts = []

        def route(r):
            u = urlsplit(r.request.url)
            if u.hostname != "owl.test":
                return r.abort()
            if u.path.startswith("/web/"):
                asset = (www / u.path[5:]).resolve()
                if not asset.is_relative_to(www):
                    return r.abort()
                return r.fulfill(path=asset if asset.is_file() else www / "index.html")
            if r.request.method == "POST" and u.path.startswith(("/devices/", "/channels/")):
                posts.append(u.path + ("?" + u.query if u.query else ""))
            r.fulfill(json={
                "/devices/dev1": device, "/devices/unknown": device,
                "/channels": {"items": [channel], "total": 1},
                "/channels/ch1/play": {"items": [stream]},
            }.get(u.path, {"items": [], "msg": "ok"}))

        with sync_playwright() as pw:
            browser = pw.chromium.launch(executable_path=shutil.which("chromium"))
            page = browser.new_page(locale="zh-CN")
            page.set_default_timeout(10000)
            page.route("**/*", route)
            page.add_init_script("""(() => {
                localStorage.setItem('GOWVP_TOKEN','test');
                localStorage.setItem('i18nextLng','zh');
                window.calls = [];
                window.owlNativePlayer = {
                    play: (id,url) => {calls.push(url); return new Promise(()=>{});},
                    stop: async () => calls.push("stop")
                };
            """ + (frontend / "native-player.js").read_text(encoding="utf-8") + "\n})();")

            def open_channels():
                page.goto("http://owl.test/web/channels?did=dev1", wait_until="domcontentloaded")
                return page.get_by_text("重启", exact=True)

            restart = open_channels()
            restart.click()
            page.locator(".ant-popconfirm .ant-btn-default").click()
            self.assertEqual(posts, [])
            restart.click()
            page.locator(".ant-popconfirm .ant-btn-primary").click()
            page.get_by_text("重启指令已发送").first.wait_for()
            self.assertEqual(posts, ["/devices/dev1/restart"])
            page.locator("tr button").last.click()
            page.wait_for_function("calls.length === 1")
            self.assertEqual(posts[-1], "/channels/ch1/play?streamnumber=1")
            self.assertEqual(page.evaluate("calls[0]"), stream["ws-flv"])
            page.get_by_role("button", name="RTSP", exact=True).click()
            for index, label in enumerate(("主码流", "子码流")):
                page.get_by_label(label).click()
                page.wait_for_function("n => calls.length >= n", arg=5 + index * 2)
                self.assertEqual(posts[-2:], ["/channels/ch1/stop", f"/channels/ch1/play?streamnumber={index}"])
                self.assertEqual(page.evaluate("calls.slice(-2)"), ["stop", stream["rtsp"]])
                self.assertEqual(page.get_by_label(label).get_attribute("aria-pressed"), "true")
                self.assertEqual(page.locator(".owl-inline-player").count(), 1)
            self.assertEqual(len(posts), 6)
            device["is_online"] = False
            restart = open_channels()
            restart.wait_for()
            self.assertTrue(restart.is_disabled())
            browser.close()
