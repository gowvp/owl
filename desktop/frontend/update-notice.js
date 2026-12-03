// Private capability lives only in the local desktop WebView's injection.
// A refresh reconnects to the same host-side confirmation/progress state.
async function request(action, version = "") {
  const res = await fetch(route, {
    method: "POST",
    headers: {"Content-Type": "application/json", "X-Owl-Desktop-Update-Token": secret},
    body: JSON.stringify({action, version}),
    cache: "no-store"
  });
  const result = await res.json();
  if (!res.ok) throw new Error(result.error || "更新请求失败");
  return result;
}
function mountUpdateNotice() {
  let checking = false, acting = false, revision = 0;
  const view = createUpdateDialog(async (action, version) => {
    acting = true;
    revision++;
    try { view.render(await request(action, version)); }
    finally { acting = false; }
  });
  async function poll() {
    if (checking || acting) return;
    checking = true;
    const at = revision;
    try {
      const state = await request("status");
      if (!acting && at === revision) view.render(state);
    } catch (_) {
      // During restart the local server is briefly unavailable.
    } finally { checking = false; }
  }
  void poll();
  const timer = setInterval(poll, 1500);
  window.addEventListener("pagehide", () => clearInterval(timer), {once:true});
}
if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", mountUpdateNotice, {once:true});
else mountUpdateNotice();
