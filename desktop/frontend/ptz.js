// Desktop-only GB28181 control panel. Uses the authenticated selected server API.
function mountPTZ(){
 const panels=new Map();
 async function api(id,body){
  const token=localStorage.getItem("GOWVP_TOKEN");
  if(!token)throw new Error("请先登录");
  const response=await fetch("/channels/"+encodeURIComponent(id)+"/ptz/"+(body?"advanced":"presets"),{
   keepalive:true,signal:AbortSignal.timeout(12000),method:body?"POST":"GET",headers:{Authorization:"Bearer "+token,"Content-Type":"application/json"},
   ...(body?{body:JSON.stringify(body)}:{})
  });
  const data=await response.json();
  if(!response.ok||data.code && data.code!==0)throw new Error(data.msg||"云台请求失败");
  return data.data??data;
 }
 function create(dialog,id){
  const panel=document.createElement("details");
  panel.className="owl-desktop-ptz";
  panel.style.cssText="position:absolute;right:18px;top:54px;z-index:60;width:292px;max-height:calc(100% - 80px);overflow:auto;background:#fffffff5;color:#222;border:1px solid #ddd;border-radius:14px;padding:12px;font-size:12px;box-shadow:0 8px 30px #0002";
  panel.setAttribute("data-vaul-no-drag","");
  panel.innerHTML='<summary style="cursor:pointer;font-weight:600">国标云台控制</summary>';
  const status=document.createElement("div");status.setAttribute("role","status");
  let disposed=false,held=null,chain=Promise.resolve();
  function send(body){
   const request=chain.catch(()=>{}).then(()=>api(id,body));chain=request;
   request.then(()=>{if(!disposed)status.textContent="指令已发送";},e=>{if(!disposed)status.textContent=e.message;});
   return request;
  }
  function stop(){
   if(!held)return;
   const action=held.action;held=null;
   send(action==="focus"||action==="iris"?{action,operation:"stop"}:{action:"stop"}).catch(()=>{});
  }
  function group(title){
   const f=document.createElement("fieldset"),l=document.createElement("legend");
   f.style.cssText="border:0;border-top:1px solid #ddd;padding:8px 0;margin:8px 0";
   l.textContent=title;f.append(l);panel.append(f);return f;
  }
  function button(parent,text,handler){
   const b=document.createElement("button");b.type="button";b.textContent=text;
   b.style.cssText="border:1px solid #ddd;border-radius:6px;background:#f5f5f7;padding:5px 7px;margin:3px;cursor:pointer;color:#222";
   b.onclick=()=>void handler();parent.append(b);return b;
  }
  function number(parent,label,min,max,value){
   const l=document.createElement("label");l.textContent=label+" ";
   const n=document.createElement("input");n.type="number";n.min=min;n.max=max;n.value=value;
   n.style.cssText="width:58px;border:1px solid #ddd;border-radius:5px;padding:4px;background:white;color:#222";
   l.append(n);parent.append(l);
   return ()=>{const v=Number(n.value);if(!Number.isInteger(v)||v<min||v>max)throw new Error(label+"范围 "+min+"–"+max);return v;};
  }
  function command(parent,text,body){
   button(parent,text,()=>{try{send(body()).catch(()=>{});}catch(e){status.textContent=e.message;}});
  }
  const motion=group("方向 / 变倍（按住操作）"),speed=number(motion,"速度",1,255,100);
  function hold(parent,text,body,action){
   const b=button(parent,text,()=>{});
   b.onpointerdown=e=>{
    e.preventDefault();if(held)return;
    try{
     const cmd=body(),marker={action};held=marker;b.setPointerCapture(e.pointerId);
     send(cmd).catch(()=>{});
     setTimeout(()=>{if(held===marker)stop();},3000);
    }catch(error){status.textContent=error.message;}
   };
   b.onkeydown=e=>{
    if((e.key===" "||e.key==="Enter")&&!e.repeat&&!held){
     e.preventDefault();
     try{const cmd=body(),marker={action};held=marker;send(cmd).catch(()=>{});setTimeout(()=>{if(held===marker)stop();},3000);}
     catch(error){status.textContent=error.message;}
    }
   };
   b.onkeyup=stop;
   b.onpointerup=stop;b.onpointercancel=stop;b.onlostpointercapture=stop;b.onblur=stop;
  }
  // Keep action objects unique so an older safety timer cannot stop a new press.
  for(const [text,direction]of [["↖","upleft"],["↑","up"],["↗","upright"],["←","left"],["→","right"],["↙","downleft"],["↓","down"],["↘","downright"],["放大","zoomin"],["缩小","zoomout"]])
   hold(motion,text,()=>({action:"continuous",direction,speed:speed()/255}),"continuous");
  command(motion,"停止",()=>({action:"stop"}));
  const lens=group("聚焦 / 光圈（按住操作）");
  for(const [text,action,operation]of [["近焦","focus","near"],["远焦","focus","far"],["光圈开","iris","in"],["光圈关","iris","out"]])
   hold(lens,text,()=>({action,operation,value:speed()}),action);
  const presets=group("预置位"),preset=number(presets,"编号",1,255,1);
  const list=document.createElement("select");list.setAttribute("aria-label","设备预置位");list.style.maxWidth="100%";
  list.onchange=()=>{presets.querySelector("input").value=list.value;};presets.append(list);
  button(presets,"查询",async()=>{
   status.textContent="正在查询设备预置位…";
   try{
    const result=await api(id);if(disposed)return;
    list.replaceChildren();
    for(const item of result.items??[]){const o=document.createElement("option");o.value=item.id;o.textContent=item.id+" · "+(item.name||"未命名");list.append(o);}
    if(list.value)presets.querySelector("input").value=list.value;
    status.textContent="设备返回 "+list.options.length+" 个预置位";
   }catch(e){status.textContent=e.message;}
  });
  for(const [text,operation]of [["设置","set"],["调用","goto"],["删除","remove"]])
   command(presets,text,()=>({action:"preset",operation,id:preset()}));
  const cruise=group("基础巡航"),cruiseID=number(cruise,"组号",1,255,1),point=number(cruise,"预置位",1,255,1);
  for(const [text,operation]of [["添加点","add"],["删除点","remove"]])
   command(cruise,text,()=>({action:"cruise",operation,id:cruiseID(),point:point()}));
  const cruiseSpeed=number(cruise,"速度",1,4095,100),dwell=number(cruise,"停留秒",1,4095,5);
  command(cruise,"设置速度",()=>({action:"cruise",operation:"speed",id:cruiseID(),value:cruiseSpeed()}));
  command(cruise,"设置停留",()=>({action:"cruise",operation:"time",id:cruiseID(),value:dwell()}));
  for(const [text,operation]of [["开始","start"],["停止","stop"]])
   command(cruise,text,()=>({action:"cruise",operation,id:cruiseID()}));
  const scan=group("基础扫描"),scanID=number(scan,"组号",0,255,1),scanSpeed=number(scan,"速度",1,4095,100);
  for(const [text,operation]of [["设左边界","left"],["设右边界","right"],["开始","start"],["停止","stop"]])
   command(scan,text,()=>({action:"scan",operation,id:scanID()}));
  command(scan,"设置速度",()=>({action:"scan",operation:"speed",id:scanID(),value:scanSpeed()}));
  panel.append(status);
  for(const event of ["pointerdown","pointerup","keydown","keyup","click"])panel.addEventListener(event,e=>e.stopPropagation());
  panel.addEventListener("toggle",()=>{if(!panel.open)stop();});
  window.addEventListener("blur",stop);dialog.append(panel);
  return {id,panel,dispose(){stop();disposed=true;window.removeEventListener("blur",stop);panel.remove();}};
 }
 function sync(){
  for(const [dialog,state]of panels)if(!dialog.isConnected||dialog.dataset.state==="closed"){state.dispose();panels.delete(dialog);}
  for(const dialog of document.querySelectorAll('[role="dialog"]')){
   if(dialog.dataset.state==="closed")continue;
   const id=streams.get(dialog.querySelector("input[readonly]")?.value)?._channel,old=panels.get(dialog);
   if(old?.id===id)continue;
   if(old){old.dispose();panels.delete(dialog);}
   if(id?.startsWith("ch")&&dialog.querySelector("video"))panels.set(dialog,create(dialog,id));
  }
 }
 const timer=setInterval(sync,300);
 window.addEventListener("pagehide",()=>{clearInterval(timer);for(const state of panels.values())state.dispose();},{once:true});
}
if(document.readyState==="loading")document.addEventListener("DOMContentLoaded",mountPTZ,{once:true});
else mountPTZ();
