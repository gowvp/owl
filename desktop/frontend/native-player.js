// Runs inside the trusted desktop WebView only. Keep www.zip untouched:
// observe the public play API, then augment its existing protocol buttons.
const bridge = window.owlNativePlayer;
const protocols = new Map([["FLV", "flv"], ["RTSP", "rtsp"], ["RTMP", "rtmp"]]);
const streams = new Map();
const addresses = ["webrtc", "flv", "ws-flv", "hls", "rtsp", "rtmp"];
const pending = new WeakMap();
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

function remember(payload) {
  // Axios returns the response body's items directly; tolerate a wrapped body.
  const items = payload?.items ?? payload?.data?.items;
  if (!Array.isArray(items)) return;
  for (const row of items) {
    if (!row || typeof row !== "object") continue;
    const item = {};
    for (const key of addresses)
      if (typeof row[key] === "string" && row[key]) item[key] = row[key];
    for (const url of Object.values(item)) streams.set(url, item);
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
        remember(this.responseType === "json" ? this.response : JSON.parse(this.responseText));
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
      if (response.ok) response.clone().json().then(remember).catch(() => {});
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
  return input && dialog ? {input, dialog} : null;
}

function stillCurrent(session) {
  return session.dialog.isConnected && session.dialog.dataset.state !== "closed" &&
    session.input.isConnected && session.input.value === session.link;
}

function finish(session, resume = true) {
  if (active === session) active = null;
  clearInterval(session.timer);
  session.controller.abort();
  session.overlay?.remove();
  if (session.video?.isConnected) {
    session.video.muted = session.muted;
    if (resume && stillCurrent(session) && (session.wasPlaying || session.video.srcObject))
      session.video.play().catch(() => {});
  }
  session.button.removeAttribute("aria-pressed");
  void bridge.stop(session.id).catch(() => {});
}

function start(button, context, url) {
  if (active) finish(active);
  const video = context.dialog.querySelector("video");
  const session = {
    ...context, button, link: context.input.value, id: "release-" + Date.now() + "-" + (++sequence),
    controller: new AbortController(), video, muted: video?.muted, wasPlaying: video && !video.paused
  };
  active = session;
  button.setAttribute("aria-pressed", "true");
  if (video) {
    video.muted = true;
    video.pause();
    const overlay = document.createElement("div");
    overlay.className = "absolute inset-0 flex items-center justify-center bg-black rounded-lg z-10";
    overlay.style.color = "white";
    overlay.setAttribute("role", "status");
    overlay.textContent = "正在打开原生播放器…";
    video.parentElement.append(overlay);
    session.overlay = overlay;
  }
  session.timer = setInterval(async () => {
    if (active !== session) return;
    if (!stillCurrent(session)) { finish(session, false); return; }
    if (session.video && !session.video.paused) session.video.pause();
    if (!session.ready || session.checking) return;
    session.checking = true;
    try {
      const result = await bridge.status(session.id);
      if (active === session && !result.playing) {
        finish(session);
        if (result.error) window.alert(result.error);
      }
    } catch (_) {
      if (active === session) finish(session);
    } finally { session.checking = false; }
  }, 500);
  bridge.play(session.id, url, session.controller.signal).then(() => {
    if (active !== session) { void bridge.stop(session.id).catch(() => {}); return; }
    session.ready = true;
    if (session.overlay) session.overlay.textContent = "正在原生 libmpv 窗口播放 · 关闭窗口返回网页播放器";
  }).catch(error => {
    if (active !== session) return;
    finish(session);
    window.alert("原生播放器启动失败：" + (error?.message ?? error));
  });
}

document.addEventListener("click", event => {
  const button = event.target instanceof Element ? event.target.closest("button") : null;
  if (!button || button.disabled) return;
  const name = button.textContent.trim();
  if (name !== "WebRTC" && !protocols.has(name)) return;
  const context = protocolGroup(button);
  if (!context) return;
  if (name === "WebRTC") {
    if (active?.dialog === context.dialog) finish(active, false);
    return; // retain the upstream WebRTC player
  }
  const url = streams.get(context.input.value)?.[protocols.get(name)];
  if (!url) return; // unrecognized future frontend: retain upstream behavior
  event.preventDefault();
  event.stopImmediatePropagation();
  start(button, context, url);
}, true);
window.addEventListener("pagehide", () => { if (active) finish(active, false); });
