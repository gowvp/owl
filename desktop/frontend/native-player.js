// Runs inside the trusted desktop WebView only. Keep www.zip untouched:
// observe the public play API, then augment its existing protocol buttons.
const bridge = window.owlNativePlayer;
const protocols = new Map([["WS-FLV", "ws-flv"], ["FLV", "flv"], ["RTSP", "rtsp"], ["RTMP", "rtmp"]]);
const streams = new Map();
const addresses = ["webrtc", "flv", "ws-flv", "hls", "rtsp", "rtmp"];
const pending = new WeakMap();
const defaultSelection = new WeakMap();
const streamSwitches = new WeakMap();
let active = null;
let sequence = 0;

try {
  if (localStorage.getItem("player_protocols_expanded") === null)
    localStorage.setItem("player_protocols_expanded", "true");
} catch (_) {}

function isPlayRequest(method, url) {
  try {
    const parsed = new URL(url, location.href);
    return String(method).toUpperCase() === "POST" && parsed.origin === location.origin &&
      /^\/(?:api\/)?channels\/[^/]+\/play\/?$/.test(parsed.pathname);
  } catch (_) { return false; }
}

function remember(payload, requestURL) {
  const request = new URL(requestURL, location.href);
  const channel = request.pathname.match(/channels\/([^/]+)\/play/)[1];
  // Axios returns the response body's items directly; tolerate a wrapped body.
  const items = payload?.items ?? payload?.data?.items;
  if (!Array.isArray(items)) return;
  for (const row of items) {
    if (!row || typeof row !== "object") continue;
    const item = {_channel:decodeURIComponent(channel), _number:request.searchParams.get("streamnumber")};
    for (const key of addresses)
      if (typeof row[key] === "string" && row[key]) item[key] = row[key];
    for (const key of addresses) if(item[key]) streams.set(item[key], item);
  }
  // Match the current visible play link rather than the last response (which
  // could be a different channel arriving out of order).
  while (streams.size > 192) streams.delete(streams.keys().next().value);
}

const xhrOpen = XMLHttpRequest.prototype.open;
XMLHttpRequest.prototype.open = function(method, url, ...args) {
  const tracking = isPlayRequest(method, url);
  const result = xhrOpen.call(this, method, url, ...args);
  const marker = {};
  pending.set(this, marker);
  if (tracking) {
    this.addEventListener("load", () => {
      if (pending.get(this) !== marker || this.status < 200 || this.status >= 300) return;
      try {
        remember(this.responseType === "json" ? this.response : JSON.parse(this.responseText), url);
      } catch (_) {}
    }, {once: true});
  }
  return result;
};

const originalFetch = window.fetch;
window.fetch = function(input, init) {
  const promise = originalFetch.call(this, input, init);
  if (isPlayRequest(init?.method ?? input?.method ?? "GET", input?.url ?? input)) {
    return promise.then(response => {
      if (response.ok) response.clone().json().then(data=>remember(data,input?.url ?? input)).catch(() => {});
      return response;
    });
  }
  return promise;
};

function protocolGroup(button) {
  const group = button.parentElement;
  if (!group) return null;
  const names = new Set(Array.from(group.querySelectorAll("button"), el => el.textContent.trim()));
  if (!["WebRTC", "FLV", "RTSP", "RTMP"].every(name => names.has(name))) return null;
  const input = group.parentElement?.querySelector("input[readonly]");
  const dialog = group.closest('[role="dialog"]');
  // The footer's collapsed toggle also shows the selected protocol. Find
  // its text node without replacing React-owned controls or the chevron.
  const toggle = group.parentElement?.previousElementSibling?.querySelector("button");
  const label = toggle && Array.from(toggle.childNodes).find(node =>
    node.nodeType === Node.TEXT_NODE && (node.textContent.trim() === "WebRTC" || protocols.has(node.textContent.trim())));
  return input && dialog ? {input, dialog, group, label} : null;
}

// Keep the upstream layout: only native protocol buttons and the existing
// video's rectangular region are adapted. The original www.zip is unchanged.
const nativeStyle = document.createElement("style");
nativeStyle.textContent = `
button[data-owl-native-protocol] > svg { display: none !important; }
/* Ant Design's copy tooltip is portalled outside the protocol group. */
body:has(button[data-owl-native-protocol]:hover) .ant-tooltip { visibility: hidden !important; }
[data-owl-native-active-group] button:not([data-owl-native-selected]) { background:#f5f5f7 !important; color:#6e6e73 !important; border-color:rgba(0,0,0,.06) !important; box-shadow:none !important; }
button[data-owl-native-selected] { background:#1d1d1f !important; color:#fff !important; border-color:#1d1d1f !important; }
.owl-inline-player { position:absolute; inset:0; display:flex; align-items:center; justify-content:center; background:#000; color:white; z-index:20; overflow:hidden; border-radius:inherit; }
.owl-inline-player canvas[hidden], .owl-inline-status[hidden] { display:none !important; }
.owl-inline-player canvas { display:block; width:100%; height:100%; object-fit:contain; }
.owl-inline-status { position:absolute; left:8px; right:8px; text-align:center; padding:12px; font-size:14px; white-space:pre-wrap; }
.owl-inline-controls { position:absolute; bottom:0; left:0; right:0; display:flex; justify-content:center; gap:8px; padding:16px 8px 8px; background:linear-gradient(transparent,#000b); opacity:0; transition:opacity .18s; }
.owl-inline-player:hover .owl-inline-controls, .owl-inline-player:focus-within .owl-inline-controls { opacity:1; }
.owl-inline-controls button { border:0; border-radius:5px; background:#ffffff25; color:#fff; font:inherit; font-size:12px; padding:6px 10px; cursor:pointer; }
.owl-inline-controls button:hover { background:#ffffff45; }
.owl-inline-player.owl-inline-expanded { position:fixed; inset:0; width:100vw; height:100vh; z-index:2147483646; border-radius:0; }
.owl-inline-player:fullscreen { width:100vw; height:100vh; border-radius:0; }
`;

function decorateButtons() {
  for (const button of document.querySelectorAll('[role="dialog"] button')) {
    const name = button.textContent.trim();
    if (!protocols.has(name)) continue;
    const ctx = protocolGroup(button);
    if (!ctx) continue;
    button.dataset.owlNativeProtocol = name;
    button.title = "点击播放 " + name;
  }
}

function mountNativePlayerStyle() {
  (document.head || document.documentElement).appendChild(nativeStyle);
  new MutationObserver(decorateButtons).observe(document.documentElement, {subtree:true, childList:true});
  decorateButtons();
}
// Some WebViews execute injected JS before the document root exists. Keep
// API observation installed immediately, but mount the DOM adapter when ready.
if (document.documentElement) mountNativePlayerStyle();
else document.addEventListener("DOMContentLoaded", mountNativePlayerStyle, {once:true});
// Suppress the upstream copy tooltip; the button now plays, not copies.
document.addEventListener("mouseover", event => {
  const button = event.target instanceof Element ? event.target.closest("button[data-owl-native-protocol]") : null;
  if (button) event.stopImmediatePropagation();
}, true);

function stillCurrent(session) {
  return session.dialog.isConnected && session.dialog.dataset.state !== "closed" &&
    session.input.isConnected && session.overlay.isConnected &&
    (session.input.value === session.originalLink || session.input.value === session.url);
}

function finish(session, resume = true) {
  if (active === session) active = null;
  clearInterval(session.timer);
  clearTimeout(session.retryTimer);
  session.controller.abort();
  if (document.fullscreenElement === session.overlay) document.exitFullscreen().catch(() => {});
  session.overlay.remove();
  if (session.input.isConnected && session.input.value === session.url) session.input.value = session.originalLink;
  if (session.label?.textContent === session.name) session.label.textContent = session.originalLabel;
  session.button.removeAttribute("aria-pressed");
  delete session.button.dataset.owlNativeSelected;
  delete session.group.dataset.owlNativeActiveGroup;
  if (session.video?.isConnected) {
    session.video.muted = session.muted;
    if (resume && session.dialog.isConnected && session.input.value === session.originalLink &&
        (session.wasPlaying || session.video.srcObject)) session.video.play().catch(() => {});
  }
  void bridge.stop(session.id).catch(() => {});
}

function syncSelection(session) {
  if (!stillCurrent(session)) return false;
  if (session.input.value === session.originalLink) session.input.value = session.url;
  session.group.dataset.owlNativeActiveGroup = "";
  session.button.dataset.owlNativeSelected = "";
  session.button.setAttribute("aria-pressed", "true");
  if (session.label?.isConnected && session.label.textContent !== session.name) session.label.textContent = session.name;
  if (!session.video.paused) session.video.pause();
  session.video.muted = true;
  return true;
}

function failure(session, error) {
  if (active !== session || !stillCurrent(session) || session.retrying) return;
  session.retrying = true;
  session.ready = false;
  session.controller.abort();
  session.retries = (session.retries || 0) + 1;
  const delay = Math.min(30, 2 ** Math.min(session.retries, 5));
  session.status.textContent = "连接中断，" + delay + " 秒后自动重连（第 " + session.retries + " 次）";
  session.status.hidden = false;
  session.canvas.hidden = true;
  session.retryTimer = setTimeout(async () => {
    if (active !== session || !stillCurrent(session)) return;
    await bridge.stop(session.id).catch(() => {});
    if (active !== session) return;
    session.controller = new AbortController();
    connect(session);
  }, delay * 1000);
}
function connect(session) {
  session.retrying=false;
  session.lastFrame=Date.now();
  bridge.play(session.id,session.url,session.controller.signal,session.width).then(async result=>{
    if(active!==session){void bridge.stop(session.id).catch(()=>{});return;}
    session.ready=true;
    await bridge.control(session.id,"volume",session.volume);
    await bridge.control(session.id,"mute",session.mutedNative);
    await bridge.control(session.id,"pause",session.paused);
    return displayFrames(session,result.width,result.height);
  }).catch(error=>{
    if(active===session&&!session.controller.signal.aborted) failure(session,error);
  });
}

async function displayFrames(session, width, height) {
  if (!Number.isInteger(width) || !Number.isInteger(height) || width < 320 || width > 1280 ||
      height !== width * 9 / 16) throw new Error("无效的原生视频尺寸");
  const canvas = session.canvas;
  canvas.width = width;
  canvas.height = height;
  const ctx = canvas.getContext("2d", {alpha:false});
  if (!ctx) throw new Error("无法创建视频画布");
  const image = ctx.createImageData(width, height);
  const frame = image.data;
  const stream = await bridge.frames(session.id, session.controller.signal);
  const reader = stream.getReader();
  let received = 0;
  try {
    for (;;) {
      const {done,value} = await reader.read();
      if (done) break;
      if (active !== session || session.controller.signal.aborted) return;
      let offset = 0;
      while (offset < value.length) {
        const size = Math.min(frame.length - received, value.length - offset);
        frame.set(value.subarray(offset, offset + size), received);
        received += size;
        offset += size;
        if (received === frame.length) {
          ctx.putImageData(image,0,0);
          received = 0;
          canvas.hidden = false;
          session.retries = 0;
          session.lastFrame=Date.now();
          session.status.hidden = true;
        }
      }
    }
    if (active === session && !session.controller.signal.aborted) {
      const result = await bridge.status(session.id).catch(() => ({}));
      throw new Error(result.error || "视频流已结束");
    }
  } finally {
    reader.cancel().catch(() => {});
    reader.releaseLock();
  }
}

function createControl(session, bar, text, handler) {
  const button = document.createElement("button");
  button.type = "button";
  button.textContent = text;
  button.addEventListener("click", event => {
    event.stopPropagation();
    void handler(button);
  });
  bar.append(button);
  return button;
}

function start(button, context, url) {
  if (active) finish(active, false);
  const video = context.dialog.querySelector("video");
  if (!video?.parentElement) return;
  const session = {
    ...context, button, url, name:button.textContent.trim(), originalLabel:context.label?.textContent, originalLink:context.input.value, id:"inline-"+Date.now()+"-"+(++sequence),
    controller:new AbortController(), video, muted:video.muted, wasPlaying:!video.paused,
    paused:false, mutedNative:false, volume:Math.max(0,Math.min(100,Number(localStorage.getItem("owl-player-volume")??80)))
  };
  active=session;
  video.muted=true;
  video.pause();
  const overlay=document.createElement("div");
  overlay.className="owl-inline-player";
  overlay.tabIndex=0;
  overlay.setAttribute("aria-label","原生视频播放器");
  const canvas=document.createElement("canvas");
  canvas.hidden=true;
  const status=document.createElement("div");
  status.className="owl-inline-status";
  status.setAttribute("role","status");
  status.textContent="加载中";
  const bar=document.createElement("div");
  bar.className="owl-inline-controls";
  bar.setAttribute("data-vaul-no-drag","");
  // The surrounding drawer handles pointer gestures. Keep player controls
  // out of that handler so clicks and range dragging reach their own targets.
  for(const type of ["pointerdown","pointerup","touchstart","touchend","dblclick"])
    bar.addEventListener(type,event=>event.stopPropagation());
  Object.assign(session,{overlay,canvas,status});
  const volumeLabel=document.createElement("label");
  volumeLabel.style.cssText="display:flex;align-items:center;gap:6px;font-size:12px;color:white";
  volumeLabel.textContent="音量";
  const volume=document.createElement("input");
  volume.type="range";volume.min="0";volume.max="100";volume.value=String(session.volume);
  volume.setAttribute("aria-label","音量");
  volume.style.cssText="width:90px;accent-color:white";
  const volumeValue=document.createElement("span");volumeValue.textContent=volume.value+"%";
  volume.oninput=()=>{
    session.volume=Number(volume.value);volumeValue.textContent=volume.value+"%";
    localStorage.setItem("owl-player-volume",volume.value);
    if(session.ready) void bridge.control(session.id,"volume",session.volume).catch(error=>failure(session,error));
  };
  volumeLabel.append(volume,volumeValue);bar.append(volumeLabel);
  const fullButton=createControl(session,bar,"全屏",fullscreen);
  async function fullscreen() {
    if(document.fullscreenElement===overlay) {
      await document.exitFullscreen();
      fullButton.textContent="全屏";
      return;
    }
    if(overlay.classList.contains("owl-inline-expanded")) {
      overlay.classList.remove("owl-inline-expanded");
      fullButton.textContent="全屏";
      return;
    }
    try {
      if(!overlay.requestFullscreen) throw new Error("Fullscreen API unavailable");
      await overlay.requestFullscreen();
    } catch(_) {
      overlay.classList.add("owl-inline-expanded");
    }
    fullButton.textContent="退出全屏";
  }
  overlay.addEventListener("fullscreenchange",()=>{
    if(!document.fullscreenElement)fullButton.textContent="全屏";
  });
  overlay.addEventListener("keydown",event=>{
    if(event.target instanceof HTMLInputElement) return;
    if(event.key.toLowerCase()==="f") {
      event.preventDefault();event.stopPropagation();void fullscreen();
    } else if(event.key==="Escape" && overlay.classList.contains("owl-inline-expanded")) {
      event.preventDefault();event.stopPropagation();
      overlay.classList.remove("owl-inline-expanded");fullButton.textContent="全屏";
    }
  });
  overlay.addEventListener("dblclick",()=>void fullscreen());
  overlay.append(canvas,status,bar);
  video.parentElement.append(overlay);
  syncSelection(session);
  const width=Math.min(1280,Math.max(320,Math.round(video.clientWidth*(window.devicePixelRatio||1))));
  session.timer=setInterval(()=>{
    if(active===session && !syncSelection(session)) finish(session,false);
    else if(active===session && session.ready && !session.paused && Date.now()-session.lastFrame>20000)
      failure(session,new Error("视频接收超时"));
  },250);
  session.width=width;
  connect(session);
}

// The upstream release itself starts WebRTC after the Play API resolves.
// Switch the actual opened drawer to its own WS-FLV URL exactly once per
// channel response. Manual choices (including WebRTC) are not overridden.
function selectDefaultProtocol() {
  for (const dialog of document.querySelectorAll('[role="dialog"]')) {
    if (dialog.dataset.state === "closed" || dialog.getClientRects().length === 0) {
      defaultSelection.delete(dialog);
      streamSwitches.delete(dialog);
      continue;
    }
    const button = Array.from(dialog.querySelectorAll("button")).find(b => b.textContent.trim() === "WS-FLV" && protocolGroup(b));
    if (!button) continue;
    const context = protocolGroup(button);
    if (!context || !context.dialog.querySelector("video")) continue;
    const item = streams.get(context.input.value);
    if (!item || defaultSelection.get(dialog) === item) continue;
    // If protocol selection controls have not committed the new React state,
    // wait for the next pass instead of switching to a stale stream.
    if (button.disabled && item["ws-flv"]) continue;
    const switching = streamSwitches.get(dialog);
    streamSwitches.delete(dialog);
    defaultSelection.set(dialog, item);
    if (switching && switching.channel === item._channel && switching.number === item._number) {
      if (switching.name === "WebRTC" && item.webrtc) continue;
      const url = item[protocols.get(switching.name)];
      const selected = Array.from(context.group.querySelectorAll("button")).find(b => b.textContent.trim() === switching.name);
      if (url && selected && !selected.disabled) {
        start(selected, context, url);
        continue;
      }
    }
    if (item["ws-flv"] && !button.disabled) start(button, context, item["ws-flv"]);
    // Missing WS-FLV leaves upstream WebRTC usable; manual FLV is available; HLS remains an upstream copy action.
  }
}
// The controlled input's value is a property, not necessarily a DOM mutation.
const defaultTimer = setInterval(selectDefaultProtocol, 150);

document.addEventListener("click", event => {
  const button = event.target instanceof Element ? event.target.closest("button") : null;
  if (!button || button.disabled) return;
  const name = button.textContent.trim();
  // Let www own StopPlay, Play, the pending state and error messages. Stop
  // native retries before StopPlay: both streams can share the same ZLM URL.
  const label = button.getAttribute("aria-label");
  if (label === "主码流" || label === "子码流") {
    const dialog = button.closest('[role="dialog"]');
    const previous = defaultSelection.get(dialog);
    if (previous && button.getAttribute("aria-pressed") === "false") {
      const session = active?.dialog === dialog ? active : null;
      streamSwitches.set(dialog, {
        channel:previous._channel, number:label === "主码流" ? "0" : "1",
        name:session?.name ?? "WebRTC"
      });
      if (session) finish(session, false);
    }
    return;
  }
  if (active && active.input.parentElement?.contains(button) && name === "" && button.querySelector("svg")) {
    // The explicit link-copy control remains a copy control; protocol buttons
    // do not copy. Keep the selected native stream address in the clipboard.
    event.preventDefault();event.stopImmediatePropagation();
    void navigator.clipboard?.writeText(active.url).catch(()=>{});
    return;
  }
  if (name !== "WebRTC" && !protocols.has(name)) return;
  const context = protocolGroup(button);
  if (!context) return;
  const item = streams.get(context.input.value);
  streamSwitches.delete(context.dialog);
  if (item) defaultSelection.set(context.dialog, item);
  if (!protocols.has(name)) {
    if (active?.dialog === context.dialog) finish(active, false);
    return;
  }
  const url = item?.[protocols.get(name)];
  event.preventDefault();
  event.stopImmediatePropagation();
  const video = context.dialog.querySelector("video");
  if (!url || !video?.parentElement) {
    if (video?.parentElement) {
      const notice=document.createElement("div");
      notice.className="owl-inline-player";
      notice.textContent="没有可用的 "+name+" 播放地址";
      video.parentElement.append(notice);
      setTimeout(()=>notice.remove(),2500);
    }
    return;
  }
  start(button, context, url);
}, true);
window.addEventListener("pagehide", () => { clearInterval(defaultTimer); if(active) finish(active,false); });
