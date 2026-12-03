(() => {
  if (window.top !== window || window.__owlWebUpdate) return;
  window.__owlWebUpdate = true;
  let busy = false, seen = "", nextCheck = 0;
  const token = () => localStorage.getItem("GOWVP_TOKEN");
  const headers = () => ({ Authorization: "Bearer " + token() });
  const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

  function status(text) {
    let el = document.getElementById("owl-upgrade-status");
    if (!el) {
      el = document.createElement("div");
      el.id = "owl-upgrade-status";
      el.setAttribute("role", "status");
      Object.assign(el.style, {
        position: "fixed", bottom: "24px", left: "50%",
        transform: "translateX(-50%)", padding: "12px 20px",
        borderRadius: "12px", background: "#1d1d1f", color: "white",
        boxShadow: "0 8px 24px #0003", zIndex: "2147483647",
        fontSize: "14px", maxWidth: "90vw", textAlign: "center"
      });
      document.body.append(el);
    }
    el.textContent = text;
  }

  async function upgrade(info) {
    busy = true;
    status("正在下载并校验升级包…");
    try {
      const res = await fetch("/app/upgrade", {
        method: "POST",
        headers: { ...headers(), "Content-Type": "application/json" },
        body: JSON.stringify({ version: info.new_version })
      });
      if (!res.ok || !res.body) throw new Error("升级请求失败 (" + res.status + ")");
      const reader = res.body.getReader(), decoder = new TextDecoder();
      let buffer = "", completed = false;
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let end;
        while ((end = buffer.indexOf("\n\n")) >= 0) {
          const block = buffer.slice(0, end);
          buffer = buffer.slice(end + 2);
          const event = block.match(/^event: (.+)$/m)?.[1];
          const data = JSON.parse(block.match(/^data: (.+)$/m)?.[1] ?? "{}");
          if (event === "error") throw new Error(data.msg || "升级失败");
          if (event === "progress") status("正在下载升级包：" + data.percent + "%");
          if (event === "complete") completed = true;
        }
      }
      if (!completed) throw new Error("升级未完成");
      status("升级包校验成功，等待桌面服务重启…");
      for (let i = 0; i < 60; i++) {
        await sleep(2000);
        try {
          const health = await fetch("/health", { cache: "no-store" });
          if (health.ok) {
            const data = await health.json();
            if ((data.data ?? data).version === info.new_version) {
              location.reload();
              return;
            }
          }
        } catch (_) {}
      }
      status("请稍后刷新页面，或检查本机 update.log");
    } catch (error) {
      status("升级失败：" + String(error.message ?? error));
      setTimeout(() => document.getElementById("owl-upgrade-status")?.remove(), 10000);
    } finally {
      busy = false;
    }
  }

  async function check() {
    if (busy || !token() || window.owlNativePlayer || Date.now() < nextCheck) return;
    nextCheck = Date.now() + 5 * 60 * 1000;
    try {
      const res = await fetch("/app/desktop/version/check", { headers: headers(), cache: "no-store" });
      if (!res.ok) return;
      const info = await res.json();
      nextCheck = Date.now() + 30 * 60 * 1000;
      if (!info.has_new_version || info.new_version === seen) return;
      seen = info.new_version;
      if (window.confirm("发现新版本 " + info.new_version + "（当前 " + info.current_version + "）\n\n确认后将在运行 owl 的电脑上下载、安装完整桌面包并重启服务。配置和录像目录保留。是否立即升级？")) {
        await upgrade(info);
      }
    } catch (_) {}
  }
  setTimeout(check, 8000);
  setInterval(check, 15000);
})();
