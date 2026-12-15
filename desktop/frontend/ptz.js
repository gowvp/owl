// Runs alongside native-player.js inside the trusted desktop origin.
function mountPTZ() {
  const panels = new Map();
  async function request(channel, body, signal) {
    const token = localStorage.getItem("GOWVP_TOKEN");
    if (!token) throw Error("请先登录");
    const res = await fetch(
      "/channels/" + encodeURIComponent(channel) + "/ptz/" + (body ? "advanced" : "presets"),
      {
        method: body ? "POST" : "GET",
        keepalive: !!body,
        signal,
        headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" },
        body: body ? JSON.stringify(body) : undefined,
      },
    );
    const data = await res.json().catch(() => null);
    if (!res.ok || !data || (data.code && data.code !== 0))
      throw Error(
        data?.msg ||
          data?.message ||
          (res.status === 404 ? "服务端未支持国标云台，请升级服务端" : "云台请求失败"),
      );
    return data.data ?? data;
  }
  function create(tab, channel) {
    const host = document.createElement("div");
    host.className = "owl-desktop-ptz";
    host.setAttribute("data-vaul-no-drag", "");
    // Keep React's original children intact. Restore them simply by removing this host.
    const hide = document.createElement("style");
    hide.textContent = '[role="tabpanel"] > .owl-desktop-ptz ~ * {display:none!important}';
    host.append(hide);
    const shadow = host.attachShadow({ mode: "open" });
    function el(parent, tag, cls = "", text = "") {
      const node = document.createElement(tag);
      node.className = cls;
      node.textContent = text;
      parent.append(node);
      return node;
    }
    el(shadow, "style", "", ptzCSS);
    const root = el(shadow, "div", "panel");
    const motion = el(root, "div", "motion card");
    const wheel = el(motion, "div", "wheel");
    const speedRow = el(motion, "label", "flex speed", "速度");
    const speed = el(speedRow, "input");
    Object.assign(speed, { type: "range", min: 1, max: 255, value: 128 });
    const output = el(speedRow, "output", "", speed.value);
    speed.oninput = () => (output.value = speed.value);
    const optics = el(motion, "div");
    const tools = el(root, "div", "tools card");
    const tabs = el(tools, "div", "sub");
    const status = el(root, "div", "note");
    status.setAttribute("role", "status");
    let held = null,
      disposed = false,
      query,
      sequence = 0;
    function report(message, error = false) {
      status.textContent = message;
      status.classList.toggle("error", error);
    }
    function button(parent, label, click, cls = "") {
      const b = el(parent, "button", cls, label);
      b.type = "button";
      b.title = label;
      b.setAttribute("aria-label", label);
      if (click)
        b.onclick = async () => {
          if (disposed || b.disabled) return;
          b.disabled = true;
          try {
            await click();
          } catch (e) {
            report(e.message, true);
          } finally {
            b.disabled = false;
          }
        };
      return b;
    }
    // Only static paths are interpolated. Device labels always use textContent.
    function icon(node, path) {
      node.innerHTML = '<svg aria-hidden="true" viewBox="0 0 24 24"><path d="' + path + '"/></svg>';
    }
    function number(parent, label, value, max = 255, min = 1) {
      const input = el(parent, "input");
      Object.assign(input, { type: "number", required: true, min, max, value });
      input.setAttribute("aria-label", label);
      return input;
    }
    function read(input) {
      if (!input.checkValidity())
        throw Error(input.getAttribute("aria-label") + "范围 " + input.min + "–" + input.max);
      return input.valueAsNumber;
    }
    async function send(cmd) {
      const seq = ++sequence;
      try {
        await request(channel, cmd, AbortSignal.timeout(12000));
        if (seq === sequence) report("指令已发送");
        return true;
      } catch (e) {
        if (seq === sequence) report(e.message, true);
        return false;
      }
    }
    // A slow SIP acknowledgement must never hold up the release command.
    function stop() {
      if (!held) return;
      const { action, b, timer } = held;
      held = null;
      clearTimeout(timer);
      b.classList.remove("held");
      return send(action === "continuous" ? { action: "stop" } : { action, operation: "stop" });
    }
    function hold(parent, label, action, operation, path) {
      const b = button(parent, label);
      icon(b, path);
      function begin(event) {
        if (held || disposed) return;
        event.preventDefault();
        if (event.pointerId !== undefined) b.setPointerCapture(event.pointerId);
        b.classList.add("held");
        held = { action, b, timer: setTimeout(stop, 3000) };
        const value = speed.valueAsNumber;
        void send(
          action === "continuous"
            ? { action, direction: operation, speed: value / 255 }
            : { action, operation, value },
        );
      }
      const release = () => {
        if (held?.b === b) stop();
      };
      b.onpointerdown = (e) => {
        if (e.button === 0) begin(e);
      };
      b.onkeydown = (e) => {
        if (!e.repeat && (e.key === " " || e.key === "Enter")) begin(e);
      };
      b.onkeyup = (e) => {
        if (e.key === " " || e.key === "Enter") release();
      };
      b.onblur = b.onpointerup = b.onpointercancel = b.onlostpointercapture = release;
      return b;
    }
    const center = button(wheel, "停止", () => (held ? stop() : send({ action: "stop" })), "stop");
    center.replaceChildren(document.createElement("b"));
    ["up", "upright", "right", "downright", "down", "downleft", "left", "upleft"].forEach((dir, i) => {
      hold(
        wheel,
        ["上", "右上", "右", "右下", "下", "左下", "左", "左上"][i],
        "continuous",
        dir,
        "M6 15l6-6 6 6",
      ).style.setProperty("--a", i * 45 + "deg");
    });
    for (const [name, action, minus, plus, path] of [
      [
        "变倍",
        "continuous",
        ["缩小", "zoomout"],
        ["放大", "zoomin"],
        "M18 10a8 8 0 1 1-16 0 8 8 0 1 1 16 0 M16 16l6 6 M7 10h6 M10 7v6",
      ],
      [
        "聚焦",
        "focus",
        ["近焦", "near"],
        ["远焦", "far"],
        "M3 8V3h5 M16 3h5v5 M21 16v5h-5 M8 21H3v-5 M16 12a4 4 0 1 1-8 0 4 4 0 1 1 8 0",
      ],
      [
        "光圈",
        "iris",
        ["光圈关", "out"],
        ["光圈开", "in"],
        "M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0 M3 7h12l6 10H9L3 7 M9 17l-3-5 6-10 M15 7l3 5-6 10",
      ],
    ]) {
      const row = el(optics, "div", "line", name);
      row.insertAdjacentHTML("afterbegin", '<svg viewBox="0 0 24 24"><path d="' + path + '"/></svg>');
      const lens = el(row, "div", "flex lens");
      hold(lens, minus[0], action, minus[1], "M5 12h14");
      el(lens, "i");
      hold(lens, plus[0], action, plus[1], "M5 12h14 M12 5v14");
    }
    const panes = ["预置位", "巡航", "扫描"].map((title, i) => {
      const pane = el(tools, "div", "pane");
      pane.hidden = i !== 0;
      button(
        tabs,
        title,
        () => {
          panes.forEach((p, j) => {
            p.hidden = i !== j;
            tabs.children[j].classList.toggle("on", i === j);
          });
        },
        i === 0 ? "on" : "",
      );
      return pane;
    });
    const choices = el(root, "datalist");
    choices.id = "preset-options";
    const list = el(panes[0], "div");
    const editor = el(panes[0], "div", "line");
    editor.hidden = true;
    const bar = el(panes[0], "div", "flex add");
    let presets = [];
    async function refresh() {
      query?.abort();
      const current = (query = new AbortController());
      const timer = setTimeout(() => current.abort(), 12000);
      list.replaceChildren();
      el(list, "div", "note", "正在查询预置位…");
      try {
        const data = await request(channel, null, current.signal);
        if (disposed || query !== current) return;
        presets = (data.items ?? []).filter((p) => Number.isInteger(+p.id) && +p.id >= 1 && +p.id <= 255);
        choices.replaceChildren();
        for (const item of presets) {
          const option = el(choices, "option", "", item.name);
          option.value = item.id;
        }
        render();
      } catch (e) {
        if (!disposed && query === current)
          list.textContent = current.signal.aborted ? "查询超时，请刷新" : e.message;
      } finally {
        clearTimeout(timer);
      }
    }
    async function changePreset(operation, id) {
      if ((await send({ action: "preset", operation, id })) && !disposed) {
        editor.hidden = true;
        await refresh();
      }
    }
    function render() {
      list.replaceChildren();
      if (!presets.length) el(list, "div", "note", "暂无预置位");
      for (const item of presets) {
        const id = +item.id,
          row = el(list, "div", "line");
        el(row, "span", "idx", String(id).padStart(2, "0"));
        el(row, "span", "name", item.name || "预置位 " + id);
        button(row, "调用", () => send({ action: "preset", operation: "goto", id }), "primary");
        const more = button(
          row,
          "更多操作",
          () => {
            render();
            const options = list.children[presets.indexOf(item)];
            options.replaceChildren();
            el(options, "span", "idx", String(id));
            button(options, "设为当前位置", () => changePreset("set", id));
            button(
              options,
              "删除",
              () => {
                options.replaceChildren();
                el(options, "span", "name", "删除预置位 " + id + "？");
                button(options, "确认删除", () => changePreset("remove", id), "danger");
                button(options, "取消", render);
              },
              "primary danger",
            );
            button(options, "取消", render);
          },
          "more",
        );
        icon(more, "M5 12h.1 M12 12h.1 M19 12h.1");
      }
    }
    button(bar, "＋ 添加预置位", () => {
      editor.replaceChildren();
      editor.hidden = false;
      let id = 1;
      while (presets.some((p) => +p.id === id)) id++;
      if (id > 255) {
        editor.hidden = true;
        report("预置位已满", true);
        return;
      }
      el(editor, "span", "", "编号");
      const field = number(editor, "预置位编号", id);
      button(editor, "保存", () => {
        const value = read(field);
        if (presets.some((p) => +p.id === value)) throw Error("编号已存在，请在更多操作中设置");
        return changePreset("set", value);
      });
      button(editor, "取消", () => (editor.hidden = true));
      field.focus();
    });
    icon(
      button(bar, "刷新预置位", refresh),
      "M4 11a8 8 0 0 1 15-3l2 2 M21 4v6h-6 M20 13a8 8 0 0 1-15 3l-2-2 M3 20v-6h6",
    );
    for (const [i, action, name] of [
      [1, "cruise", "巡航"],
      [2, "scan", "扫描"],
    ]) {
      const pane = panes[i];
      const row = (text) => el(pane, "div", "line", text);
      const group = number(row(name + "组"), name + "组", 1, 255, i === 1 ? 1 : 0);
      function command(operation, params = {}) {
        return send({ action, operation, id: operation === "stop" ? 0 : read(group), ...params });
      }
      function setting(label, operation, value) {
        const line = row(label),
          input = number(line, label, value, 4095);
        button(line, "设置", () => command(operation, { value: read(input) }));
      }
      if (i === 1) {
        const line = row("预置位"),
          point = number(line, "巡航点编号", 1);
        point.className = "point";
        point.setAttribute("list", choices.id);
        button(line, "添加", () => command("add", { point: read(point) }));
        button(line, "删除", () => command("remove", { point: read(point) }));
        setting("巡航速度", "speed", 100);
        setting("停留时间（秒）", "time", 5);
      } else {
        const line = row("扫描边界");
        button(line, "设左边界", () => command("left"), "primary");
        button(line, "设右边界", () => command("right"));
        setting("扫描速度", "speed", 100);
      }
      const run = el(pane, "div", "flex");
      button(run, "开始" + name, () => command("start"), "run");
      button(run, "停止" + name, () => command("stop"), "run");
    }
    for (const event of ["pointerdown", "pointerup", "keydown", "keyup", "click"])
      host.addEventListener(event, (e) => e.stopPropagation());
    window.addEventListener("blur", stop);
    document.addEventListener("visibilitychange", stop);
    tab.prepend(host);
    void refresh();
    return {
      channel,
      host,
      dispose() {
        disposed = true;
        stop();
        query?.abort();
        window.removeEventListener("blur", stop);
        document.removeEventListener("visibilitychange", stop);
        host.remove();
      },
    };
  }
  function sync() {
    const visible = new Map();
    for (const dialog of document.querySelectorAll('[role="dialog"]:not([data-state="closed"])')) {
      const tab = dialog.querySelector(
        '[role="tabpanel"][id$="-content-ptz"][data-state="active"]:not([hidden])',
      );
      if (!tab || !tab.getClientRects().length || !dialog.querySelector("video")) continue;
      const channel = streams.get(dialog.querySelector("input[readonly]")?.value)?._channel;
      if (channel?.startsWith("ch")) visible.set(tab, channel);
    }
    for (const [tab, state] of panels) {
      if (visible.get(tab) !== state.channel || !state.host.isConnected) {
        state.dispose();
        panels.delete(tab);
      }
    }
    for (const [tab, channel] of visible) if (!panels.has(tab)) panels.set(tab, create(tab, channel));
  }
  const observer = new MutationObserver(sync);
  observer.observe(document, {
    childList: true,
    subtree: true,
    attributes: true,
    attributeFilter: ["data-state", "hidden", "value"],
  });
  // Play API responses can arrive after the tab has already rendered.
  const timer = setInterval(sync, 350);
  window.addEventListener(
    "pagehide",
    () => {
      observer.disconnect();
      clearInterval(timer);
      for (const state of panels.values()) state.dispose();
      panels.clear();
    },
    { once: true },
  );
  sync();
}
mountPTZ();
