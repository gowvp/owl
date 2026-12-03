(() => {
  const token = location.hash.slice(1);
  const form = document.getElementById("settings");
  const address = document.getElementById("address");
  const save = document.getElementById("save");
  const message = document.getElementById("message");
  let savedAddress = "";
  const mode = () => form.elements.mode.value;
  const headers = { "X-Owl-Settings-Token": token, "Content-Type": "application/json" };
  const sync = () => { address.disabled = mode() === "local"; address.required = mode() === "remote"; };
  form.addEventListener("change", sync);
  async function load() {
    try {
      const response = await fetch("/api/connection", { headers, cache: "no-store" });
      if (!response.ok) throw new Error("请从桌面端的设置菜单打开此窗口。");
      const config = await response.json();
      form.elements.mode.value = config.mode;
      address.value = savedAddress = config.address;
      if (config.startup_error) {
        const error = document.getElementById("startup-error");
        error.textContent = "本机服务未启动：" + config.startup_error;
        error.hidden = false;
      }
      sync();
      save.disabled = false;
    } catch (e) { message.textContent = e.message; }
  }
  form.addEventListener("submit", async e => {
    e.preventDefault();
    save.disabled = true;
    message.textContent = "正在保存…";
    try {
      const response = await fetch("/api/connection", {
        method: "POST", headers,
        body: JSON.stringify({ mode: mode(), address: mode() === "remote" ? address.value.trim() : savedAddress })
      });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error || "无法保存连接设置");
      message.textContent = "设置已保存，桌面端正在重启…";
    } catch (err) {
      message.textContent = err.message;
      save.disabled = false;
    }
  });
  load();
})();
