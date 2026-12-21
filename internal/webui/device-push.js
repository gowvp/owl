// Extend the settings modal shipped by gb28181_web without rebuilding the SPA.
(() => {
  if (window.top !== window || window.__owlDevicePush) return;
  window.__owlDevicePush = true;
  const saved = "********";
  const platforms = [
    ["wecom", "企业微信", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…"],
    ["dingtalk", "钉钉", "https://oapi.dingtalk.com/robot/send?access_token=…"],
    ["feishu", "飞书", "https://open.feishu.cn/open-apis/bot/v2/hook/…"],
  ];
  async function request(path = "", data) {
    const response = await fetch("/configs/device-push" + path, {
      method: path ? "POST" : data ? "PUT" : "GET",
      headers: { "Authorization": "Bearer " + localStorage.getItem("GOWVP_TOKEN"), "Content-Type": "application/json" },
      body: data ? JSON.stringify(data) : undefined,
      signal: AbortSignal.timeout(9000),
    });
    const result = await response.json();
    if (!response.ok) throw new Error(result.msg || "操作失败");
    return result;
  }

  function createPanel(english) {
    const t = (zh, en) => english ? en : zh;
    const events = [
      ["online", t("设备上线", "Device online")],
      ["offline", t("设备离线", "Device offline")],
      ["gb_alarm", t("国标设备报警", "GB28181 alarm")],
      ["ai_alarm", t("AI 检测告警", "AI detection alert")],
      ["system_warning", t("系统警告", "System warning")],
    ];
    const panel = document.createElement("section");
    panel.id = "owl-device-push";
    panel.innerHTML = `
      <style>
      #owl-device-push{flex:1;min-width:0;overflow:auto;color:#0f172a;padding:20px 22px;font-size:12px}
      #owl-device-push h4{font-size:14px;font-weight:700;margin:0 0 4px}
      #owl-device-push p{color:#64748b;font-size:12px;line-height:1.6;margin:0}
      #owl-device-push button{cursor:pointer;border-radius:10px;font-weight:600;padding:9px 15px}
      #owl-device-push fieldset{border:0;padding:0;margin:0;min-width:0}
      #owl-device-push fieldset:disabled,#owl-device-push button:disabled{opacity:.55;cursor:default}
      #owl-device-push .events{display:flex;gap:8px;margin:14px 0 20px;flex-wrap:wrap}
      #owl-device-push .event-option{position:relative;display:inline-flex;max-width:100%;cursor:pointer}
      #owl-device-push .event-option input{position:absolute;width:1px;height:1px;padding:0;margin:0;overflow:hidden;clip-path:inset(50%);white-space:nowrap}
      #owl-device-push .event-tag{display:inline-flex;align-items:center;gap:6px;min-height:32px;padding:5px 10px 5px 12px;border-radius:999px;border:1px solid #dfe5ed;background:#f8fafc;color:#475569;line-height:1.4}
      #owl-device-push .event-check{width:12px;height:12px;flex:none;visibility:hidden}
      #owl-device-push .event-option:hover .event-tag{border-color:#b0bfd2}
      #owl-device-push .event-option input:checked+.event-tag{border-color:#96b5dc;background:#eaf2ff;color:#244e8a}
      #owl-device-push .event-option input:checked+.event-tag .event-check{visibility:visible}
      #owl-device-push .event-option input:focus-visible+.event-tag{outline:2px solid #3b6db4;outline-offset:2px}
      #owl-device-push fieldset:disabled .event-option{cursor:default}
      #owl-device-push i{display:inline-block;width:7px;height:7px;border-radius:50%;background:#10b981}
      #owl-device-push .bots{display:flex;gap:4px;padding:4px;background:#f1f5f9;border-radius:12px;margin-bottom:15px}
      #owl-device-push .bots button{flex:1;padding:7px 2px;color:#64748b}
      #owl-device-push .bots [aria-pressed=true]{color:#0f172a;background:white;box-shadow:0 1px 4px #0f172a18}
      #owl-device-push .bots i{margin-left:6px;vertical-align:middle}
      #owl-device-push label{display:block;font-weight:600}
      #owl-device-push input[type=password]{display:block;width:100%;padding:9px 11px;margin:6px 0 10px;border:1px solid #dae1eb;border-radius:10px;background:white;font-weight:400}
      #owl-device-push input:focus-visible{outline:2px solid #93c5fd}
      #owl-device-push footer{display:flex;gap:8px;align-items:center;border-top:1px solid #e8edf3;padding-top:14px;margin-top:16px;flex-wrap:wrap}
      #owl-device-push output{flex:1;min-width:90px;color:#047857}
      #owl-device-push .test{background:white;border:1px solid #e2e8f0}
      #owl-device-push .save{background:#0f172a;color:white}
      #owl-push-nav[aria-pressed=true]{background:#0f172a;color:white}
      nav:has(#owl-push-nav[aria-pressed=true]) button:not(#owl-push-nav){background:none;color:#475569;box-shadow:none}
      nav:has(#owl-push-nav[aria-pressed=true]) button:not(#owl-push-nav) svg{color:#94a3b8}
      </style>
      <h4 id="owl-device-push-events">${t("通知类型", "Notification types")}</h4>
      <p>${t("选择要发送到群机器人的通知。AI 告警仅在启用 AI 分析时产生。", "Choose which notifications to send to group bots. AI alerts require AI analysis.")}</p>
      <fieldset disabled>
        <div class="events" role="group" aria-labelledby="owl-device-push-events">
          ${events.map(([key, label]) => `<label class="event-option">
            <input type="checkbox" name="${key}">
            <span class="event-tag">${label}<svg class="event-check" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m3.5 8 3 3 6-6"/></svg></span>
          </label>`).join("")}
        </div>
        <div class="bots"></div>
        <label>${t("Webhook 地址", "Webhook URL")}<input type="password" name="url" autocomplete="new-password" maxlength="2048"></label>
        <p class="wecom-note" style="min-height:62px;margin-bottom:10px;padding:10px 12px;background:#f8fafc;border-radius:10px">在企业微信群中添加群机器人，复制 ${t("Webhook 地址", "Webhook URL")}并粘贴到上方。<br>请妥善保管地址，避免泄露机器人密钥。</p>
        <label>${t("签名密钥（选填）", "Signing secret (optional)")}<input type="password" name="secret" autocomplete="new-password" maxlength="256" placeholder="${t("启用加签校验时填写", "Enter if signature verification is enabled")}"></label>
        <footer><output role="status"></output><button class="test" type="button">${t("发送测试", "Send test")}</button><button class="save" type="button">${t("保存设置", "Save settings")}</button></footer>
      </fieldset>`;
    const get = selector => panel.querySelector(selector);
    const output = get("output"), fieldset = get("fieldset");
    const url = get("[name=url]"), secret = get("[name=secret]");
    let config, index = 0, dirty = false;
    const message = (text, error = false) => {
      output.style.color = error ? "#b91c1c" : "#047857";
      output.textContent = text;
    };
    function refresh() {
      const key = platforms[index][0];
      get(".test").disabled = dirty || !config[key].url;
      get(".save").disabled = !dirty;
      platforms.forEach(([id], i) => {
        const button = get(".bots").children[i];
        button.setAttribute("aria-pressed", String(i === index));
        const dot = button.querySelector("i");
        if (config[id].url && !dot) button.append(document.createElement("i"));
        if (!config[id].url && dot) dot.remove();
      });
    }
    function select(i, feedback) {
      index = i;
      const [id, , placeholder] = platforms[i];
      url.placeholder = placeholder;
      url.value = config[id].url;
      secret.value = config[id].secret;
      get(".wecom-note").hidden = !!i;
      secret.parentElement.style.display = i ? "" : "none";
      refresh();
      message(feedback ?? (dirty ? t("保存后可测试", "Save before testing") : url.value ? t("已配置", "Configured") : ""));
    }
    platforms.forEach(([,label], i) => {
      const button = document.createElement("button");
      button.type = "button";
      button.textContent = t(label, ["WeCom", "DingTalk", "Feishu"][i]);
      button.onclick = () => select(i);
      get(".bots").append(button);
    });
    for (const input of [url, secret]) input.onfocus = () => { if (input.value === saved) input.select(); };
    fieldset.oninput = e => {
      const input = e.target;
      if (input.type === "checkbox") config[input.name] = input.checked;
      else {
        const bot = config[platforms[index][0]];
        if (input === url && bot.secret === saved) bot.secret = secret.value = "";
        bot[input.name] = input.value;
      }
      dirty = true;
      refresh();
      message(t("保存后可测试", "Save before testing"));
    };
    async function run(action) {
      // Lock interaction without triggering disabled styles across the form.
      if (fieldset.inert) return;
      fieldset.inert = true;
      panel.setAttribute("aria-busy", "true");
      const progress = setTimeout(() => message(action === "test" ? t("正在发送…", "Sending…") :
        action === "save" ? t("正在保存…", "Saving…") : t("正在加载…", "Loading…")), 350);
      try {
        if (action === "test") {
          await request("/test/" + platforms[index][0]);
          message(t("测试消息已发送", "Test message sent"));
        } else {
          config = await request("", action === "save" ? config : undefined);
          dirty = false;
          for (const [key] of events) get("[name="+key+"]").checked = Boolean(config[key]);
          select(index, action === "save" ? t("已保存，立即生效", "Saved and active") : undefined);
        }
      } catch (err) { message(err.message, true); }
      finally {
        clearTimeout(progress);
        fieldset.disabled = !config;
        fieldset.inert = false;
        panel.removeAttribute("aria-busy");
      }
    }
    get(".save").onclick = () => run("save");
    get(".test").onclick = () => run("test");
    run("load");
    return panel;
  }

  function mount() {
    for (const nav of document.querySelectorAll("nav")) {
      if (nav.querySelector("#owl-push-nav") || (!nav.hasAttribute("data-owl-settings-nav") &&
          (!nav.textContent.includes("账户设置") || !nav.textContent.includes("收流配置")))) continue;
      const content = nav.nextElementSibling;
      if (!content) continue;
      const button = document.createElement("button");
      button.id = "owl-push-nav";
      button.type = "button";
      button.className = "flex items-center gap-2.5 w-full px-3 py-2 rounded-xl text-xs font-semibold cursor-pointer text-slate-600 hover:bg-slate-100/70";
      button.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" stroke="currentColor" stroke-width="2" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9M10 21h4"/></svg>Webhook';
      nav.insertBefore(button,nav.lastElementChild);
      let panel;
      button.onclick = () => {
        const english = /^en/i.test(nav.dataset.owlSettingsLang || localStorage.getItem("i18nextLng") || "zh");
        if (!panel || panel.dataset.english !== String(english)) {
          panel?.remove();
          panel = createPanel(english);
          panel.dataset.english = String(english);
          content.after(panel);
        }
        content.hidden = true;
        panel.hidden = false;
        button.setAttribute("aria-pressed","true");
      };
      nav.addEventListener("click", e => {
        if (panel && !button.contains(e.target)) {
          panel.hidden = true;
          content.hidden = false;
          button.setAttribute("aria-pressed","false");
        }
      });
    }
  }
  new MutationObserver(records => {
    if (records.some(r => Array.from(r.addedNodes).some(n => n.nodeType === 1 && (n.matches("nav") || n.querySelector("nav"))))) mount();
  }).observe(document.body,{childList:true,subtree:true});
  mount();
})();
