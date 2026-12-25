// Enhance the embedded GB28181 simulator page shipped by gb28181_web without
// rebuilding the SPA. Provides a media source library, per-channel source
// binding and automatic probe details on top of Owl's /simulator API.
(() => {
  if (window.top !== window || window.__owlSimulator) return;
  window.__owlSimulator = true;
  const ROUTE = /\/developer\/simulator\/?$/;
  let panel = null, reopen = null, ui = null;
  let state = null, busy = false, collapsed = false, formReady = false;
  let seq = 0, fetching = false, errorText = "";
  let sourceSig = "", channelSig = "", dialogAction = "ADD";

  const $id = (root, id) => root.querySelector("#" + id);
  const make = (tag, cls, text) => {
    const node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text != null) node.textContent = text;
    return node;
  };
  const fmtNum = v => Number.isInteger(v) ? String(v) : String(Math.round(v * 100) / 100);
  const fmtDuration = seconds => {
    const t = Math.round(seconds), h = Math.floor(t / 3600), m = Math.floor((t % 3600) / 60), s = t % 60;
    return (h ? h + ":" : "") + String(m).padStart(2, "0") + ":" + String(s).padStart(2, "0");
  };
  const maskURL = raw => {
    try {
      const u = new URL(raw);
      if (u.password) u.password = "***";
      return u.toString();
    } catch { return raw; }
  };
  const statusOf = src => {
    if (src.Available) return ["可用", "on"];
    if (src.Error) return ["不可用", "bad"];
    return ["待解析", ""];
  };
  const detailOf = src => {
    const parts = [];
    if (src.VideoCodec) {
      let v = src.VideoCodec;
      if (src.Width && src.Height) v += " " + src.Width + "x" + src.Height;
      if (src.FPS) v += " " + fmtNum(src.FPS) + "fps";
      parts.push(v);
    }
    if (src.AudioCodec) {
      let a = src.AudioCodec;
      if (src.SampleRate) a += " " + src.SampleRate + "Hz";
      if (src.AudioChannels) a += " " + src.AudioChannels + "ch";
      parts.push(a);
    } else if (src.Available) parts.push("无音频");
    if (src.Duration) parts.push(fmtDuration(src.Duration));
    if (src.Kind === "live") parts.push(maskURL(src.URL || ""));
    else if (src.Path) parts.push(src.Path);
    return parts.join(" · ") || (src.Error ? "" : "尚未解析");
  };
  const sourceByID = id => (state && state.Sources || []).find(x => x.ID === id);

  function setError(message) {
    errorText = message || "";
    if (!panel) return;
    const node = $id(panel, "owl-sim-error");
    if (node) {
      node.hidden = !errorText;
      node.textContent = errorText;
    }
  }

  async function request(path, method, body, contentType, clearError) {
    if (clearError) setError("");
    const headers = { "Authorization": "Bearer " + (localStorage.getItem("GOWVP_TOKEN") || "") };
    if (contentType) headers["Content-Type"] = contentType;
    const response = await fetch(path, { method, headers, body, cache: "no-store" });
    const text = await response.text();
    let data = null;
    if (text) {
      try { data = JSON.parse(text); } catch { data = null; }
    }
    if (!response.ok) {
      const msg = data && (data.msg || data.error || data.message);
      throw new Error(msg || text || ("请求失败（" + response.status + "）"));
    }
    return data;
  }

  async function apply(path, method, body, contentType) {
    const data = await request(path, method, body, contentType, false);
    if (data && data.Config) renderState(data);
    return data;
  }

  async function mutate(fn, clearError = true) {
    if (busy) return false;
    busy = true;
    const my = ++seq;
    if (clearError) setError("");
    render();
    try {
      await fn();
      return true;
    } catch (err) {
      if (my === seq) setError(err && err.message ? err.message : String(err));
      return false;
    } finally {
      busy = false;
      if (my === seq) render();
    }
  }

  async function refresh(clearError = false) {
    if (busy || fetching) return;
    fetching = true;
    const my = ++seq;
    try {
      const data = await request("/simulator", "GET", null, null, clearError && my === seq);
      if (my === seq && !busy && data) renderState(data);
    } catch (err) {
      if (my === seq && !busy) setError(err && err.message ? err.message : String(err));
    } finally {
      fetching = false;
    }
  }

  function buildPanel() {
    const root = document.createElement("div");
    root.id = "owl-sim-panel";
    root.innerHTML = `<style>
#owl-sim-panel{position:fixed;inset:0;z-index:2147483000;background:#f4f6f9;color:#192338;font:14px/1.6 system-ui,"Microsoft YaHei",sans-serif;overflow:auto;padding-bottom:28px}
#owl-sim-panel *{box-sizing:border-box}
#owl-sim-panel .os-header{position:sticky;top:0;z-index:3;display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap;background:#fff;border-bottom:1px solid #e1e6ec;padding:14px 30px}
#owl-sim-panel .os-row{display:flex;align-items:center;gap:10px;flex-wrap:wrap}
#owl-sim-panel h1{font-size:20px;font-weight:700;letter-spacing:-.6px;margin:0}
#owl-sim-panel h2{font-size:16px;font-weight:700;margin:0}
#owl-sim-panel small{font-size:13px;color:#657489;margin-left:8px;font-weight:400}
#owl-sim-panel .os-main{max-width:1440px;margin:0 auto;display:grid;grid-template-columns:306px minmax(0,1fr);gap:20px;padding:24px}
#owl-sim-panel .os-col{display:grid;gap:18px;align-content:start;min-width:0}
#owl-sim-panel .os-card{background:#fff;border-radius:16px;padding:21px;border:1px solid #e1e6ed;box-shadow:0 3px 10px #233c5905;min-width:0}
#owl-sim-panel .os-head{display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap;margin-bottom:12px}
#owl-sim-panel label{display:block;margin:12px 0;font-size:13px;color:#657489}
#owl-sim-panel input,#owl-sim-panel select{display:block;width:100%;margin-top:5px;padding:8px 12px;border-radius:8px;border:1px solid #d9e0ea;background:#fafbfd;color:#273347;font:inherit;outline-color:#3759c7}
#owl-sim-panel input[type=file]{display:none}
#owl-sim-panel button{font:inherit;border:0;border-radius:8px;padding:8px 12px;cursor:pointer;background:#edf2fc;color:#3051aa;font-weight:550}
#owl-sim-panel button:hover{filter:brightness(.94)}
#owl-sim-panel button:disabled{opacity:.48;cursor:default}
#owl-sim-panel .os-primary{background:#1e387c;color:#fff}
#owl-sim-panel .os-danger{background:#fff0ef;color:#b3423c}
#owl-sim-panel .os-tag{display:inline-block;border-radius:20px;background:#edf1f5;color:#657489;padding:4px 10px;font-size:12px;white-space:nowrap}
#owl-sim-panel .os-tag.on{background:#e2f7f0;color:#087959}
#owl-sim-panel .os-tag.bad{background:#fff0ef;color:#b3423c}
#owl-sim-panel .os-info{display:flex;justify-content:space-between;gap:10px;padding:7px 0;border-bottom:1px dashed #e8edf3;font-size:12px;color:#657489}
#owl-sim-panel .os-info code{color:#334155;overflow-wrap:anywhere;text-align:right;font-family:ui-monospace,monospace;font-size:12px}
#owl-sim-panel .os-actions{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-top:8px}
#owl-sim-panel .os-actions #owl-sim-control{flex:1;min-width:110px}
#owl-sim-panel .os-hint{color:#758297;font-size:12px;line-height:1.65;margin:12px 0 0}
#owl-sim-panel .os-subhead{font-size:12px;font-weight:600;color:#657489;margin:14px 0 4px}
#owl-sim-panel .os-inline{display:flex;align-items:center;gap:8px;margin:8px 0}
#owl-sim-panel .os-inline input{margin-top:0;flex:1;min-width:0}
#owl-sim-panel .os-check{display:flex;align-items:center;gap:7px;margin:8px 0;font-size:13px;color:#657489;cursor:pointer}
#owl-sim-panel .os-check input{width:auto;margin:0;flex:none}
#owl-sim-panel .os-list{overflow:auto;max-height:260px}
#owl-sim-panel .os-empty{text-align:center;padding:20px 0;font-size:13px;color:#657489}
#owl-sim-panel .os-source{border-top:1px solid #eef1f5;padding:11px 0}
#owl-sim-panel .os-source-head{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
#owl-sim-panel .os-source b{overflow-wrap:anywhere;font-size:13px}
#owl-sim-panel .os-source code{display:block;font-size:12px;color:#758297;margin-top:2px;overflow-wrap:anywhere;white-space:normal;font-family:ui-monospace,monospace}
#owl-sim-panel .os-err{font-size:12px;color:#b3423c;margin-top:3px;overflow-wrap:anywhere}
#owl-sim-panel .os-source-actions{display:flex;justify-content:flex-end;gap:8px;margin-top:7px}
#owl-sim-panel .os-source-actions button{padding:4px 9px;font-size:12px}
#owl-sim-panel .os-item{border-top:1px solid #eef1f5;padding:12px 0;display:flex;align-items:center;gap:8px}
#owl-sim-panel .os-item-info{flex:1;min-width:0;overflow-wrap:anywhere}
#owl-sim-panel .os-item-info b{font-size:13px}
#owl-sim-panel .os-item-info code{display:block;font-size:12px;color:#758297;font-family:ui-monospace,monospace;white-space:normal;margin-top:2px}
#owl-sim-panel .os-item button{padding:5px 9px;font-size:12px;flex:none}
#owl-sim-panel .os-item .os-tag{flex:none}
#owl-sim-panel .os-log{font:13px/1.9 ui-monospace,monospace;white-space:pre-wrap;overflow:auto;background:#142035;border-radius:10px;color:#c7d8f4;padding:14px 17px;height:170px;margin:0}
#owl-sim-panel .os-error{margin:12px 24px 0;padding:10px 14px;border-radius:10px;background:#fff0ef;color:#b3423c;font-size:13px;overflow-wrap:anywhere}
#owl-sim-panel .os-dialog{border:1px solid #e1e6ed;border-radius:16px;padding:21px;width:400px;max-width:calc(100vw - 32px);background:#fff;color:#192338;box-shadow:0 10px 40px #0a183b33}
#owl-sim-panel .os-dialog::backdrop{background:#0a183b55}
#owl-sim-panel .os-dialog-actions{display:flex;justify-content:flex-end;gap:8px;margin-top:12px}
#owl-sim-reopen{position:fixed;right:20px;bottom:20px;z-index:2147483000;border:0;border-radius:999px;padding:10px 16px;background:#1e387c;color:#fff;font:14px/1.4 system-ui,"Microsoft YaHei",sans-serif;box-shadow:0 6px 20px #0a183b44;cursor:pointer}
@media(max-width:980px){#owl-sim-panel .os-main{grid-template-columns:1fr}}
</style>
<header class="os-header">
  <div><h1>Owl · 国标设备模拟器</h1><small>GB/T 28181 · 内嵌模式</small></div>
  <div class="os-row">
    <span id="owl-sim-reg" class="os-tag">未注册</span>
    <span id="owl-sim-sub" class="os-tag">未订阅</span>
    <span id="owl-sim-live" class="os-tag">0 路推流</span>
    <button type="button" id="owl-sim-close" class="os-btn">返回原页面</button>
  </div>
</header>
<div id="owl-sim-error" class="os-error" role="alert" hidden></div>
<div class="os-main">
  <section class="os-card">
    <div class="os-head"><h2>平台连接</h2><span class="os-tag">内嵌模式</span></div>
    <div class="os-info"><span>平台地址</span><code id="owl-sim-server"></code></div>
    <div class="os-info"><span>平台国标编号</span><code id="owl-sim-platform"></code></div>
    <form id="owl-sim-config-form">
      <label>模拟设备编号<input id="owl-sim-device" name="Device" pattern="[0-9]{20}" maxlength="20" required></label>
      <label>注册密码<input id="owl-sim-password" name="Password" type="password" autocomplete="off"></label>
      <div class="os-actions">
        <button type="button" id="owl-sim-save-config">保存配置</button>
        <button type="button" id="owl-sim-clear-password" class="os-danger" hidden>清除密码</button>
        <button type="submit" id="owl-sim-control" class="os-primary">注册设备</button>
      </div>
    </form>
    <p class="os-hint">使用独立的 20 位测试设备编号，避免与真实设备冲突。配置保存至 Owl 配置目录的 simulator.toml。</p>
  </section>
  <div class="os-col">
    <section class="os-card">
      <div class="os-head"><h2>媒体源库</h2><span id="owl-sim-source-count" class="os-tag"></span></div>
      <div class="os-row"><button type="button" id="owl-sim-pick-videos">＋ 选择 MP4（可多选）</button><input type="file" id="owl-sim-video-files" accept=".mp4,video/mp4" multiple></div>
      <label class="os-check"><input type="checkbox" id="owl-sim-video-transcode"> 本地 MP4 转码为基线 H.264（自动优先 GPU/核显硬件编码）</label>
      <div class="os-subhead">视频文件</div><div id="owl-sim-video-list" class="os-list"></div>
      <div class="os-subhead">直播流源</div>
      <div class="os-inline"><input id="owl-sim-stream-url" placeholder="rtsp:// / rtmp:// / udp://..."></div>
      <div class="os-inline"><input id="owl-sim-stream-name" maxlength="96" placeholder="名称（可选）"><button type="button" id="owl-sim-add-live">添加直播流</button></div>
      <label class="os-check"><input type="checkbox" id="owl-sim-stream-transcode"> 转码为基线 H.264（自动优先 GPU/核显硬件编码，提升 WebRTC 兼容性）</label>
      <div id="owl-sim-live-list" class="os-list"></div>
      <p class="os-hint">加入后自动解析编码、分辨率、帧率与音频信息并标记是否可用；可在通道中分别绑定视频文件或直播流源。本地 MP4 添加时可勾选转码，也可在源列表随时切换；MP4 转码仅输出视频轨。转码会自动选择当前设备可用的硬件编码器（NVENC / QSV / AMF / VideoToolbox），不可用时回退 libx264。上传、添加直播流、重新解析、切换转码模式或删除源前需停止模拟器。</p>
    </section>
    <section class="os-card">
      <div class="os-head"><h2>模拟通道 <small id="owl-sim-channel-count"></small></h2><button type="button" id="owl-sim-add-channel">＋ 添加通道</button></div>
      <div id="owl-sim-channel-list" class="os-list"></div>
      <p class="os-hint">订阅生效后自动推送目录变化。每个通道按所选媒体源推流：MP4 循环播放，直播流按需拉流转 PS 并自动重连。</p>
    </section>
    <section class="os-card"><div class="os-head"><h2>信令日志</h2></div><pre id="owl-sim-log" class="os-log"></pre></section>
  </div>
</div>
<dialog id="owl-sim-dialog" class="os-dialog"><form id="owl-sim-edit-form">
  <h2 id="owl-sim-dialog-title"></h2>
  <label>国标通道编号<input id="owl-sim-edit-id" pattern="[0-9]{20}" maxlength="20" required></label>
  <label>通道名称<input id="owl-sim-edit-name" maxlength="32" required></label>
  <label id="owl-sim-edit-source-field">媒体源<select id="owl-sim-edit-source" required></select></label>
  <div class="os-dialog-actions"><button type="button" id="owl-sim-edit-cancel">取消</button><button type="submit" id="owl-sim-edit-save" class="os-primary">保存</button></div>
</form></dialog>`;
    return root;
  }

  function collect(root) {
    const ids = ["owl-sim-reg", "owl-sim-sub", "owl-sim-live", "owl-sim-close", "owl-sim-error",
      "owl-sim-server", "owl-sim-platform", "owl-sim-config-form", "owl-sim-device", "owl-sim-password",
      "owl-sim-save-config", "owl-sim-clear-password", "owl-sim-control", "owl-sim-source-count",
      "owl-sim-pick-videos", "owl-sim-video-files", "owl-sim-video-transcode", "owl-sim-video-list", "owl-sim-stream-url",
      "owl-sim-stream-name", "owl-sim-stream-transcode", "owl-sim-add-live", "owl-sim-live-list", "owl-sim-channel-count",
      "owl-sim-add-channel", "owl-sim-channel-list", "owl-sim-log", "owl-sim-dialog",
      "owl-sim-edit-form", "owl-sim-dialog-title", "owl-sim-edit-id", "owl-sim-edit-name",
      "owl-sim-edit-source-field", "owl-sim-edit-source", "owl-sim-edit-cancel", "owl-sim-edit-save"];
    const out = {};
    for (const id of ids) out[id] = $id(root, id);
    return out;
  }

  function fillSourceOptions(selected) {
    const sel = ui["owl-sim-edit-source"];
    sel.replaceChildren();
    const list = state && state.Sources || [];
    const placeholder = make("option", "", list.length ? "请选择媒体源" : "暂无媒体源，请先添加");
    placeholder.value = "";
    sel.append(placeholder);
    for (const [kind, label] of [["file", "视频文件"], ["live", "直播流源"]]) {
      const items = list.filter(x => x.Kind === kind);
      if (!items.length) continue;
      const group = make("optgroup");
      group.label = label;
      for (const src of items) {
        const opt = make("option", "", src.Name + (src.Available ? "（可用）" : "（不可用）"));
        opt.value = src.ID;
        group.append(opt);
      }
      sel.append(group);
    }
    sel.value = selected || "";
  }

  function openEditor(action, ch) {
    dialogAction = action;
    ui["owl-sim-dialog-title"].textContent = { ADD: "添加通道", UPDATE: "编辑通道", DEL: "确认删除通道？" }[action];
    ui["owl-sim-edit-id"].readOnly = action !== "ADD";
    ui["owl-sim-edit-name"].readOnly = action === "DEL";
    ui["owl-sim-edit-id"].value = ch && ch.ID || "";
    ui["owl-sim-edit-name"].value = ch && ch.Name || "";
    ui["owl-sim-edit-source-field"].style.display = action === "DEL" ? "none" : "";
    if (action !== "DEL") fillSourceOptions(ch && ch.SourceID || "");
    ui["owl-sim-edit-save"].textContent = action === "DEL" ? "确认删除" : "保存";
    ui["owl-sim-dialog"].showModal();
  }

  function renderSources(s) {
    const disabled = busy || s.Running;
    ui["owl-sim-source-count"].textContent = (s.Sources || []).length + " 个";
    ui["owl-sim-pick-videos"].disabled = disabled;
    ui["owl-sim-video-transcode"].disabled = disabled;
    ui["owl-sim-add-live"].disabled = disabled;
    ui["owl-sim-stream-url"].disabled = disabled;
    ui["owl-sim-stream-name"].disabled = disabled;
    ui["owl-sim-stream-transcode"].disabled = disabled;
    for (const [listID, kind] of [["owl-sim-video-list", "file"], ["owl-sim-live-list", "live"]]) {
      const list = ui[listID];
      list.replaceChildren();
      const items = (s.Sources || []).filter(x => x.Kind === kind);
      if (!items.length) {
        list.append(make("div", "os-empty", kind === "file" ? "暂无视频文件" : "暂无直播流源"));
        continue;
      }
      for (const src of items) {
        const item = make("div", "os-source");
        const head = make("div", "os-source-head");
        head.append(make("b", "", src.Name || (src.Kind === "file" ? "未命名视频" : "直播流")));
        const [text, cls] = statusOf(src);
        head.append(make("span", "os-tag" + (cls ? " " + cls : ""), text));
        item.append(head);
        item.append(make("code", "", detailOf(src)));
        item.append(make("code", "", src.Transcode ? "模式：转码为基线 H.264 去B帧 " + (src.TranscodeEncoder || "自动选择") : "模式：" + (src.Kind === "live" ? "直通拷贝" : "直通封装")));
        if (src.Error) item.append(make("div", "os-err", src.Error));
        const actions = make("div", "os-source-actions");
        const mode = make("button", "os-btn", src.Transcode ? "关闭转码" : "转码基线");
        mode.type = "button";
        mode.disabled = disabled;
        mode.onclick = () => mutate(() => apply("/simulator/source/transcode", "POST", JSON.stringify({ ID: src.ID, Transcode: !src.Transcode }), "application/json"));
        actions.append(mode);
        const re = make("button", "os-btn", "重新解析");
        re.type = "button";
        re.disabled = disabled;
        re.onclick = () => mutate(() => apply("/simulator/source/reprobe", "POST", JSON.stringify({ ID: src.ID }), "application/json"));
        const del = make("button", "os-danger", "删除");
        del.type = "button";
        del.disabled = disabled;
        del.onclick = () => {
          if (confirm("确认删除媒体源「" + (src.Name || "") + "」？")) {
            mutate(() => apply("/simulator/source/delete", "POST", JSON.stringify({ ID: src.ID }), "application/json"));
          }
        };
        actions.append(re, del);
        item.append(actions);
        list.append(item);
      }
    }
  }

  function renderChannels(s) {
    const list = ui["owl-sim-channel-list"];
    list.replaceChildren();
    ui["owl-sim-channel-count"].textContent = (s.Channels || []).length + " / 32";
    ui["owl-sim-add-channel"].disabled = busy || !(s.Sources || []).length;
    if (!(s.Channels || []).length) {
      list.append(make("div", "os-empty", "暂无通道"));
      return;
    }
    for (const ch of s.Channels || []) {
      const item = make("div", "os-item");
      const info = make("div", "os-item-info");
      info.append(make("b", "", ch.Name));
      info.append(make("code", "", ch.ID));
      const src = sourceByID(ch.SourceID);
      const srcLine = make("code", "");
      if (src) {
        const [text] = statusOf(src);
        srcLine.textContent = "媒体源：" + src.Name + "（" + text + "）";
        srcLine.style.color = src.Available ? "#087959" : "#b3423c";
      } else {
        srcLine.textContent = "未选择媒体源";
        srcLine.style.color = "#b3423c";
      }
      info.append(srcLine);
      item.append(info);
      item.append(make("span", ch.Online ? "os-tag on" : "os-tag", ch.Online ? "在线" : "离线"));
      for (const [label, action] of [["编辑", "UPDATE"], [ch.Online ? "下线" : "上线", ch.Online ? "OFF" : "ON"], ["删除", "DEL"]]) {
        const btn = make("button", action === "DEL" ? "os-danger" : "os-btn", label);
        btn.type = "button";
        btn.disabled = busy;
        btn.onclick = () => {
          if (action === "ON" || action === "OFF") {
            mutate(() => apply("/simulator/channel", "POST", JSON.stringify({ Event: action, ID: ch.ID, Name: ch.Name, SourceID: ch.SourceID }), "application/json"));
          } else {
            openEditor(action, ch);
          }
        };
        item.append(btn);
      }
      list.append(item);
    }
  }

  function render() {
    if (!panel || !state) return;
    const s = state;
    const regText = s.Registered ? "已注册" : s.Running ? "等待注册" : "未注册";
    ui["owl-sim-reg"].className = "os-tag" + (s.Registered ? " on" : "");
    ui["owl-sim-reg"].textContent = regText;
    ui["owl-sim-sub"].className = "os-tag" + (s.Subscribed ? " on" : "");
    ui["owl-sim-sub"].textContent = s.Subscribed ? "目录已订阅" : "目录未订阅";
    ui["owl-sim-live"].className = "os-tag" + (s.Streams > 0 ? " on" : "");
    ui["owl-sim-live"].textContent = s.Streams + " 路推流";
    ui["owl-sim-server"].textContent = s.Config && s.Config.Server || "";
    ui["owl-sim-platform"].textContent = s.Config && s.Config.Platform || "";
    if (!formReady) {
      formReady = true;
      ui["owl-sim-device"].value = s.Config && s.Config.Device || "";
    }
    ui["owl-sim-password"].placeholder = s.HasPassword ? "已设置，留空保留原密码" : "平台未设置密码时留空";
    const locked = busy || s.Running;
    ui["owl-sim-device"].disabled = locked;
    ui["owl-sim-password"].disabled = locked;
    ui["owl-sim-save-config"].disabled = locked;
    ui["owl-sim-clear-password"].hidden = !s.HasPassword;
    ui["owl-sim-clear-password"].disabled = locked;
    const noPrereq = !(s.Sources || []).length || !(s.Channels || []).length;
    ui["owl-sim-control"].disabled = busy || (!s.Running && noPrereq);
    ui["owl-sim-control"].textContent = busy ? "处理中…" : s.Running ? "注销并停止" : "注册设备";
    ui["owl-sim-control"].className = s.Running ? "os-danger" : "os-primary";
    ui["owl-sim-control"].title = !s.Running && noPrereq ? "请先添加媒体源和模拟通道" : "";
    const srcSig = JSON.stringify([s.Sources, s.Running, busy]);
    if (srcSig !== sourceSig) {
      sourceSig = srcSig;
      renderSources(s);
    }
    const chSig = JSON.stringify([s.Channels, s.Sources, s.Running, busy]);
    if (chSig !== channelSig) {
      channelSig = chSig;
      renderChannels(s);
    }
    const log = ui["owl-sim-log"];
    const text = (s.Log || []).join("\n") || "等待连接平台…";
    if (text !== log.textContent) {
      log.textContent = text;
      log.scrollTop = log.scrollHeight;
    }
  }

  function renderState(s) {
    state = s;
    render();
  }

  function bind() {
    ui["owl-sim-close"].onclick = () => setCollapsed(true);
    ui["owl-sim-config-form"].addEventListener("submit", e => {
      e.preventDefault();
      if (state && state.Running) {
        mutate(() => apply("/simulator/stop", "POST", JSON.stringify({}), "application/json"));
        return;
      }
      const device = ui["owl-sim-device"].value.trim();
      if (!/^\d{20}$/.test(device)) {
        setError("模拟设备编号应为 20 位数字");
        return;
      }
      const payload = { Device: device };
      const password = ui["owl-sim-password"].value;
      if (password) payload.Password = password;
      mutate(async () => {
        await apply("/simulator/config", "PUT", JSON.stringify(payload), "application/json");
        ui["owl-sim-password"].value = "";
        await apply("/simulator/start", "POST", JSON.stringify({}), "application/json");
      });
    });
    ui["owl-sim-save-config"].onclick = () => {
      const device = ui["owl-sim-device"].value.trim();
      if (!/^\d{20}$/.test(device)) {
        setError("模拟设备编号应为 20 位数字");
        return;
      }
      const payload = { Device: device };
      const password = ui["owl-sim-password"].value;
      if (password) payload.Password = password;
      mutate(async () => {
        await apply("/simulator/config", "PUT", JSON.stringify(payload), "application/json");
        ui["owl-sim-password"].value = "";
      });
    };
    ui["owl-sim-clear-password"].onclick = () => {
      const device = ui["owl-sim-device"].value.trim();
      if (!/^\d{20}$/.test(device)) {
        setError("模拟设备编号应为 20 位数字");
        return;
      }
      mutate(() => apply("/simulator/config", "PUT", JSON.stringify({ Device: device, Password: "" }), "application/json"));
    };
    ui["owl-sim-pick-videos"].onclick = () => {
      if (busy || !state || state.Running) return;
      ui["owl-sim-video-files"].value = "";
      ui["owl-sim-video-files"].click();
    };
    ui["owl-sim-video-files"].addEventListener("change", () => {
      const files = Array.from(ui["owl-sim-video-files"].files || []);
      if (!files.length) return;
      if (files.length > 32) {
        setError("单次最多选择 32 个 MP4 视频");
        ui["owl-sim-video-files"].value = "";
        return;
      }
      for (const file of files) {
        if (!/\.mp4$/i.test(file.name) || file.size === 0 || file.size > 256 * 1024 * 1024) {
          setError("请选择不超过 256 MiB 的非空 MP4 视频：" + file.name);
          ui["owl-sim-video-files"].value = "";
          return;
        }
      }
      const transcode = ui["owl-sim-video-transcode"].checked;
      const form = new FormData();
      for (const file of files) form.append("video", file, file.name);
      mutate(async () => {
        await apply("/simulator/video" + (transcode ? "?transcode=1" : ""), "POST", form, null);
      }).then(ok => {
        if (ok) ui["owl-sim-video-files"].value = "";
      });
    });
    ui["owl-sim-add-live"].onclick = () => {
      const url = ui["owl-sim-stream-url"].value.trim();
      if (!url) {
        setError("请填写直播流地址");
        return;
      }
      const name = ui["owl-sim-stream-name"].value.trim();
      const transcode = ui["owl-sim-stream-transcode"].checked;
      mutate(async () => {
        await apply("/simulator/live", "POST", JSON.stringify({ URL: url, Name: name, Transcode: transcode }), "application/json");
      }).then(ok => {
        if (ok) {
          ui["owl-sim-stream-url"].value = "";
          ui["owl-sim-stream-name"].value = "";
        }
      });
    };
    ui["owl-sim-add-channel"].onclick = () => openEditor("ADD", null);
    ui["owl-sim-edit-cancel"].onclick = () => ui["owl-sim-dialog"].close();
    ui["owl-sim-edit-form"].addEventListener("submit", e => {
      e.preventDefault();
      const data = { Event: dialogAction, ID: ui["owl-sim-edit-id"].value.trim(), Name: ui["owl-sim-edit-name"].value.trim() };
      if (dialogAction !== "DEL") data.SourceID = ui["owl-sim-edit-source"].value;
      ui["owl-sim-dialog"].close();
      mutate(() => apply("/simulator/channel", "POST", JSON.stringify(data), "application/json"));
    });
  }

  function setCollapsed(value) {
    collapsed = value;
    if (panel) panel.hidden = value;
    if (value) {
      if (!reopen) {
        reopen = document.createElement("button");
        reopen.id = "owl-sim-reopen";
        reopen.type = "button";
        reopen.textContent = "打开模拟器增强面板";
        reopen.onclick = () => setCollapsed(false);
      }
      reopen.hidden = false;
      document.body.append(reopen);
    } else {
      if (reopen) reopen.hidden = true;
      if (panel) refresh(true);
    }
  }

  function mount() {
    const root = buildPanel();
    document.body.append(root);
    panel = root;
    ui = collect(root);
    bind();
    state = null;
    busy = false;
    collapsed = false;
    formReady = false;
    sourceSig = "";
    channelSig = "";
    errorText = "";
    refresh(true);
  }

  function destroy() {
    if (ui && ui["owl-sim-dialog"] && ui["owl-sim-dialog"].open) {
      try { ui["owl-sim-dialog"].close(); } catch {}
    }
    if (panel) panel.remove();
    if (reopen) reopen.remove();
    panel = null;
    reopen = null;
    ui = null;
    state = null;
    busy = false;
    collapsed = false;
    formReady = false;
    sourceSig = "";
    channelSig = "";
    errorText = "";
    seq++;
  }

  let lastPoll = 0;
  function tick() {
    const active = ROUTE.test(location.pathname);
    if (!active) {
      if (panel) destroy();
      return;
    }
    if (!panel) {
      mount();
      lastPoll = Date.now();
      return;
    }
    if (!collapsed && !busy && !fetching && Date.now() - lastPoll >= 1200) {
      lastPoll = Date.now();
      refresh(false);
    }
  }
  window.addEventListener("popstate", tick);
  const timer = setInterval(tick, 600);
  window.addEventListener("pagehide", () => clearInterval(timer), { once: true });
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", tick, { once: true });
  else tick();
})();
