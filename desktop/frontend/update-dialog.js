// Shared view inside the current WebView; never creates a native window.
function createUpdateDialog(onAction) {
  const style = document.createElement("style");
  style.textContent = dialogCSS;
  (document.head || document.documentElement).append(style);
  const dialog = document.createElement("dialog");
  dialog.id = "owl-desktop-update-dialog";
  dialog.setAttribute("aria-labelledby", "owl-update-heading");
  dialog.setAttribute("aria-describedby", "owl-update-summary owl-update-note");
  dialog.innerHTML = `
    <div class="owl-update-icon" aria-hidden="true">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">
        <path d="M12 3v12m-5-5 5 5 5-5M4 15v4a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-4"/>
      </svg>
    </div>
    <h2 id="owl-update-heading"></h2>
    <p id="owl-update-summary"></p>
    <div class="owl-update-details"><span class="owl-update-current"></span><span class="owl-update-size"></span></div>
    <p id="owl-update-note" class="owl-update-note"></p>
    <div class="owl-update-progress" hidden>
      <progress max="100" aria-label="升级包下载进度"></progress>
      <p class="owl-update-progress-text" role="status"></p>
    </div>
    <p class="owl-update-error" role="alert" hidden></p>
    <div class="owl-update-actions">
      <button type="button" class="owl-update-later" autofocus>稍后</button>
      <button type="button" class="owl-update-approve">立即升级</button>
    </div>`;
  const get = selector => dialog.querySelector(selector);
  const later = get(".owl-update-later"), approve = get(".owl-update-approve");
  let state, pending = false;
  function actionable() { return state && ["available", "failed", "rollback"].includes(state.phase); }
  const action = name => {
    if (pending || !actionable() || (name === "approve" && state.phase === "rollback")) return;
    pending = true;
    later.disabled = approve.disabled = true;
    Promise.resolve(onAction(name, state.version)).catch(error => {
      const el = get(".owl-update-error");
      el.textContent = error.message || String(error);
      el.hidden = false;
    }).finally(() => {
      pending = false;
      later.disabled = approve.disabled = !actionable();
    });
  };
  later.addEventListener("click", () => action("dismiss"));
  approve.addEventListener("click", () => action("approve"));
  dialog.addEventListener("cancel", event => { event.preventDefault(); action("dismiss"); });

  document.body.append(dialog);
  function render(next) {
    if (state && JSON.stringify(state) === JSON.stringify(next)) return;
    state = next;
    if (!state.phase) {
      if (dialog.open) dialog.close();
      return;
    }
    const rollback = state.phase === "rollback";
    const inProgress = ["downloading", "preparing", "restarting"].includes(state.phase);
    get("#owl-update-heading").textContent = rollback ? "升级已回退" : "发现新版本 " + state.version;
    get("#owl-update-summary").textContent = rollback ? "新版启动失败，已恢复旧版程序。" : "Owl 有新的桌面版本可以安装。";
    get(".owl-update-details").hidden = rollback;
    get(".owl-update-current").textContent = "当前版本 " + state.current;
    get(".owl-update-size").hidden = !state.size;
    get(".owl-update-size").textContent = "升级包 " + (state.size / 1048576).toFixed(1) + " MB";
    get("#owl-update-note").textContent = rollback ? "请查看本机 update.log 了解详细信息。" :
      "确认后将下载并校验完整桌面包，完成后自动重启。配置、数据库及录像保留。";
    get(".owl-update-progress").hidden = !inProgress;
    get(".owl-update-actions").hidden = inProgress;
    get("progress").value = state.percent || 0;
    get(".owl-update-progress-text").textContent = state.phase === "restarting" ? "校验完成，正在重启桌面端…" :
      state.phase === "preparing" ? "下载完成，正在校验与准备安装…" : "正在下载升级包 · " + (state.percent || 0) + "%";
    get(".owl-update-error").hidden = state.phase !== "failed";
    get(".owl-update-error").textContent = state.phase === "failed" ? "升级失败：" + (state.error || "请稍后重试") : "";
    later.textContent = rollback ? "关闭" : "稍后";
    approve.textContent = state.phase === "failed" ? "重试" : "立即升级";
    approve.hidden = rollback;
    later.disabled = approve.disabled = pending || !actionable();
    if (!dialog.open) dialog.showModal();
  }
  return { render };
}
