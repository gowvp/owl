// Injected only in the selected top-level WebView. No connection secret or
// server preference API is available to ordinary browser clients.
(() => {
  const send = (action, payload = {}) => {
    const data = openMessage + JSON.stringify({action, ...payload});
    const port = window.chrome?.webview ?? window.webkit?.messageHandlers?.external;
    if (port?.postMessage) port.postMessage(data);
    else window._wails.invoke(data);
  };
  // WKWebView does not necessarily create a new window for target="_blank".
  // Route only Owl's known public links to the system browser.
  const projects = {
    "https://github.com/gowvp/owl": "project-owl",
    "https://github.com/gowvp/go-zlmediakit": "project-media",
    "https://s.apifox.cn/7b67c918-5f72-4f64-b71d-0593d7427b93": "project-docs",
  };
  document.addEventListener("click", (event) => {
    if (!event.isTrusted || !event.target.closest) return;
    const action = projects[event.target.closest('a[target="_blank"]')?.href];
    if (!action) return;
    event.preventDefault();
    send(action);
  }, true);
  const initial = isRemote ? location.origin : "";
  let expanded = isRemote, address = initial, waiting = false;
  const node = (tag, css) => {
    const el = document.createElement(tag);
    el.style.cssText = css;
    return el;
  };
  const gear = () => {
    const button = node("button","display:flex;align-items:center;justify-content:center;color:#64748b;background:transparent;border:0;border-radius:9px;width:36px;height:36px;cursor:pointer");
    button.type = "button";
    button.title = "服务端连接设置";
    button.setAttribute("aria-label",button.title);
    button.innerHTML = '<svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><path d="M9.7 2h4.6l.6 2.5 2.1 1.2 2.5-.7 2.2 4-1.9 1.8v2.4l1.9 1.8-2.2 4-2.5-.7-2.1 1.2-.6 2.5H9.7l-.6-2.5L7 18.3l-2.5.7-2.2-4 1.9-1.8v-2.4L2.3 9l2.2-4 2.5.7 2.1-1.2z"/><circle cx="12" cy="12" r="3.5"/></svg>';
    return button;
  };
  function mount() {
    if (document.getElementById("owl-login-server")) return;
    const form = document.querySelector('form#login, form[name="login"], #login_username')?.closest("form");
    const button = gear();
    button.id = "owl-login-server";
    if (!form) {
      const header = document.querySelector(".init-header .init-brand") ||
        (/^\/web\/?$/.test(location.pathname) && document.querySelector('[role="alert"].text-center'));
      if (header) {
        button.onclick = e => { if (e.isTrusted) send("settings"); };
        header.append(button);
      }
      return;
    }
    const title = form.parentElement.parentElement.querySelector("h1");
    const holder = title?.parentElement || form;
    holder.style.position = "relative";
    Object.assign(button.style,{position:"absolute",top:title?"38px":"-46px",right:title?"24px":"0"});
    holder.append(button);
    const row = node("div","margin-bottom:24px");
    const field = node("div","display:flex;align-items:center;gap:8px;border:1px solid #e5e7eb;border-radius:12px;height:48px;padding:0 12px;color:#94a3b8");
    field.innerHTML = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2c6 6 6 14 0 20-6-6-6-14 0-20Z"/></svg>';
    const input = node("input","min-width:0;flex:1;font-family:inherit;font-size:14px;border:0;outline:none;color:#1e293b;background:transparent");
    input.id="owl-server-address";
    input.placeholder="服务端地址（留空使用本机）";
    input.setAttribute("aria-label","服务端地址");
    input.autocomplete="off";
    input.spellcheck=false;
    input.maxLength=512;
    input.value=address;
    const reset=node("button","border:0;background:none;color:#2563eb;font-size:13px;cursor:pointer;padding:4px");
    reset.type="button";
    reset.textContent="本机";
    reset.onclick=()=>{ input.value=address="";input.focus(); };
    const error=node("div","font-size:13px;color:#b91c1c;margin-top:6px");
    error.setAttribute("role","alert");
    input.oninput=()=>{address=input.value;error.textContent="";};
    input.onfocus=()=>field.style.borderColor="#60a5fa";
    input.onblur=()=>field.style.borderColor="#e5e7eb";
    field.append(input,reset);
    row.append(field,error);
    form.prepend(row);
    const display = () => {
      row.hidden=!expanded;
      button.setAttribute("aria-expanded",String(expanded));
      button.style.background=expanded?"#eff6ff":"transparent";
      button.style.color=expanded?"#2563eb":"#64748b";
    };
    display();
    button.onclick=()=>{
      expanded=!expanded;
      if(!expanded) {input.value=address=initial;error.textContent="";}
      display();
      if(expanded){input.focus();input.select();}
    };
    form.addEventListener("submit", e=>{
      const raw=expanded ? input.value.trim() : initial;
      let target="";
      try {
        if(raw){
          const u=new URL(raw.includes("://")?raw:"http://"+raw);
          if(!/^https?:$/.test(u.protocol)||u.username||u.password||u.search||u.hash||!/^\/(web(\/(index\.html)?)?)?$/.test(u.pathname)||u.port==="0")throw Error();
          target=u.origin;
        }
      } catch {
        e.preventDefault();e.stopImmediatePropagation();
        error.textContent="请输入有效的 HTTP 或 HTTPS 服务端地址";input.focus();return;
      }
      if(target===initial) return;
      e.preventDefault();e.stopImmediatePropagation();
      if(!e.isTrusted || waiting) return;
      const username=form.querySelector("#login_username")?.value || "";
      const password=form.querySelector("#login_password")?.value || "";
      waiting=true;
      error.textContent="正在连接…";
      try { send("switch",{address:target,username,password,auto:!!form.querySelector('input[type=checkbox]:checked')}); }
      catch { waiting=false;error.textContent="请从桌面端设置菜单切换服务端"; }
    },true);
    window.addEventListener("owl-connection-error", e=>{waiting=false;error.textContent=e.detail;});
    if (pending) {
      window.addEventListener("owl-connection-fill", e=>{
        const data=e.detail;
        const fill=(id,value)=>{
          const el=form.querySelector(id);
          if(!el)return;
          Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set.call(el,value);
          el.dispatchEvent(new Event("input",{bubbles:true}));
        };
        fill("#login_username",data.username);
        fill("#login_password",data.password);
        const check=form.querySelector("input[type=checkbox]");
        if(check && data.auto!==check.checked)check.click();
        if(data.username && data.password)setTimeout(()=>form.requestSubmit(),0);
      },{once:true});
      send("ready");
    }
  }
  // Owl stores the session only after authenticating, including short auto-login.
  {
    const set=Storage.prototype.setItem;
    Storage.prototype.setItem=function(key,value){
      const result=set.call(this,key,value);
      if(this===localStorage && key==="GOWVP_TOKEN" && value)send("authenticated");
      return result;
    };
  }
  new MutationObserver(mount).observe(document,{subtree:true,childList:true});
  mount();
})();
