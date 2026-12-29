"""Supplemental Windows Wails test without CDP (Wails explicitly clears its env flags).
Use the official binary, its real native bridge and actual WebView2 DOM canvas.
Local synthetic fixture reports its own canvas, and the Win32 window is captured.
"""
import base64, ctypes, io, json, subprocess, threading, time, traceback
from ctypes import wintypes
from pathlib import Path
from PIL import Image, ImageGrab
import windows_flv_preview as base

OUT=base.OUT
REPORT=base.REPORT
REPORT["scope"]="Supplement only: actual official Wails WebView2, default runner monitor DPR. First run already proved child+Edge."
REPORT["actual_window"]=[]
pid=0
done=threading.Event()
err_queue=[]
USER32=ctypes.windll.user32
USER32.SetProcessDPIAware()
USER32.GetWindowThreadProcessId.argtypes=[wintypes.HWND, ctypes.POINTER(wintypes.DWORD)]
USER32.GetWindowRect.argtypes=[wintypes.HWND, ctypes.POINTER(wintypes.RECT)]
USER32.IsWindowVisible.argtypes=[wintypes.HWND]
CALLBACK=ctypes.WINFUNCTYPE(wintypes.BOOL,wintypes.HWND,wintypes.LPARAM)

def hwnd_for_process():
    matches=[]
    @CALLBACK
    def cb(hwnd,_):
        proc=wintypes.DWORD()
        USER32.GetWindowThreadProcessId(hwnd,ctypes.byref(proc))
        if proc.value==pid and USER32.IsWindowVisible(hwnd):
            rect=wintypes.RECT()
            if USER32.GetWindowRect(hwnd,ctypes.byref(rect)) and rect.right-rect.left>300 and rect.bottom-rect.top>200:
                matches.append((hwnd,rect))
        return True
    USER32.EnumWindows(cb,0)
    if not matches:raise RuntimeError("no visible large top-level HWND owned by official Owl process")
    return max(matches,key=lambda m:(m[1].right-m[1].left)*(m[1].bottom-m[1].top))

def window_quadrants(im):
    # Find the four prominent flat-color blocks in a real screenshot.
    # Distinguishes a zoom/crop of the upper-left red region from full picture.
    small=im.convert("RGB");small.thumbnail((360,360))
    colors=base.COLORS;found=[[] for _ in colors]
    for y in range(small.height):
        for x in range(small.width):
            pix=small.getpixel((x,y))
            for i,expected in enumerate(colors):
                if all(abs(a-b)<=45 for a,b in zip(pix,expected)):
                    found[i].append((x,y));break
    assert all(len(a)>100 for a in found),[len(a) for a in found]
    centers=[[sum(x for x,_ in v)/len(v),sum(y for _,y in v)/len(v)] for v in found]
    r,g,b,y=centers
    assert r[0]+15<g[0] and b[0]+15<y[0] and r[1]+10<b[1] and g[1]+10<y[1],centers
    return {"counts":[len(v) for v in found],"centroids":centers,"image_size":list(im.size)}

def capture(data):
    label=data["codec"]+"-"+data["scenario"]
    try: hwnd,rect=hwnd_for_process()
    except Exception as e: return {"pass":False,"codec":data["codec"],"scenario":data["scenario"],"errors":[str(e)]}
    attempts=[]
    # Pillow window capture and ordinary real screen capture. No synthetic fallback.
    for mode in ("window","screen"):
        try:
            im=ImageGrab.grab(window=hwnd) if mode=="window" else ImageGrab.grab(bbox=(rect.left,rect.top,rect.right,rect.bottom),all_screens=True)
            im.save(OUT/f"wails-real-{label}-{mode}.png")
            x=window_quadrants(im);x.update({"pass":True,"capture":mode,"codec":data["codec"],"scenario":data["scenario"]})
            return x
        except Exception as e:attempts.append(f"{mode}: {e}")
    return {"pass":False,"codec":data["codec"],"scenario":data["scenario"],"errors":attempts}

AUTO=r"""
<script>
const wait=ms=>new Promise(r=>setTimeout(r,ms));
async function until(f, limit=30000) {
  let end=Date.now()+limit;
  while(Date.now()<end){let v=f();if(v)return v;await wait(100)}
  throw Error("condition timeout: "+f.toString().slice(0,130));
}
const colors=[[255,0,0],[0,255,0],[0,0,255],[255,255,0]];
const points=[[.15,.15],[.85,.15],[.15,.85],[.85,.85]];
const post=(path,body)=>fetch(path,{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(body)});
function pixels(c){const x=c.getContext("2d"); return points.map(([u,v])=>Array.from(x.getImageData(Math.floor(c.width*u),Math.floor(c.height*v),1,1).data))}
function valid(c){return pixels(c).every((p,i)=>colors[i].every((v,j)=>Math.abs(v-p[j])<=65))}
async function record(codec,scenario){
  const c=await until(()=>{const c=document.querySelector(".owl-inline-player canvas:not([hidden])");return c&&valid(c)?c:null;});
  await wait(300); // compositor paint before Win32 capture
  const rect=c.getBoundingClientRect();
  await post("/fixture/report",{codec,scenario,width:c.width,height:c.height,dpr:devicePixelRatio,
    rect:[rect.x,rect.y,rect.width,rect.height],pixels:pixels(c),
    expanded:!!document.fullscreenElement||c.parentElement.classList.contains("owl-inline-expanded"),
    ua:navigator.userAgent,png:c.toDataURL("image/png")});
}
(async()=>{try {
  await until(()=>typeof window.owlNativePlayer==="object" && Object.isFrozen(window.owlNativePlayer),40000);
  const dialog=document.querySelector('[role="dialog"]'),video=document.querySelector("#video-box");
  for(const codec of ["h264","hevc"]){
    dialog.dataset.state="closed"; await wait(500); dialog.dataset.state="open";
    video.style.cssText="position:relative;width:360px;height:202px;background:#000";
    await selectFixture(codec); await wait(350);
    Array.from(dialog.querySelectorAll("button")).find(x=>x.textContent==="FLV").click();
    await record(codec,"small");
    video.style.cssText="position:relative;width:780px;height:438px;background:#000";
    await record(codec,"resized");
    document.querySelector(".owl-inline-controls button").click();
    await record(codec,"fullscreen");
    document.querySelector(".owl-inline-controls button").click();
  }
  await post("/fixture/done",{pass:true});
} catch(e) {await post("/fixture/done",{pass:false,error:String(e)})}})();
</script>
"""
class Handler(base.Handler):
    def do_GET(self):
        if self.path.startswith("/web"):
            b=(base.HTML+AUTO).encode()
            self.send_response(200);self.send_header("Content-Type","text/html; charset=utf-8");self.send_header("Content-Length",str(len(b)));self.end_headers();self.wfile.write(b)
        else:super().do_GET()
    def do_POST(self):
        if self.path.startswith("/fixture/"):
            try:
                size=int(self.headers.get("Content-Length","0"));assert 0<size<5_000_000
                data=json.loads(self.rfile.read(size))
                if self.path=="/fixture/report":
                    assert data["codec"] in {"h264","hevc"} and data["scenario"] in {"small","resized","fullscreen"}
                    assert data["width"]>=320 and data["height"]==data["width"]*9//16
                    base.check_pixels(data["pixels"])
                    if data["scenario"]=="fullscreen":assert data["expanded"],data
                    src=data.pop("png")
                    assert src.startswith("data:image/png;base64,")
                    img=Image.open(io.BytesIO(base64.b64decode(src.split(",",1)[1]))).convert("RGBA")
                    assert img.size==(data["width"],data["height"])
                    base.check_pixels(base.sample(img))
                    img.save(OUT/f'wails-canvas-{data["codec"]}-{data["scenario"]}.png')
                    data["pass"]=True
                    REPORT["webview2"].append(data)
                    cap=capture(data)
                    REPORT["actual_window"].append(cap)
                    print("REAL WEBVIEW2 canvas",data,"WIN32 SCREENSHOT",cap,flush=True)
                elif self.path=="/fixture/done":
                    if not data.get("pass"):err_queue.append(data.get("error","fixture failed"))
                    done.set()
                self.send_response(200);self.send_header("Content-Length","0");self.end_headers()
            except Exception as e:
                err_queue.append(str(e));done.set();self.send_error(500)
        else:super().do_POST()

def main():
    global pid
    error=None
    try:
        exe,player=base.download();base.generate()
        server=base.ThreadingHTTPServer(("127.0.0.1",0),Handler)
        threading.Thread(target=server.serve_forever,daemon=True).start()
        url=f"http://127.0.0.1:{server.server_port}"
        cfg=exe.parent/"configs";cfg.mkdir(exist_ok=True);(cfg/"desktop.json").write_text(json.dumps({"mode":"remote","address":url}))
        with (OUT/"wails.stderr.log").open("wb") as logs:
            proc=subprocess.Popen([str(exe)],cwd=exe.parent,stdout=logs,stderr=logs)
            pid=proc.pid
            try:
                if not done.wait(120):raise RuntimeError("official WebView2 did not complete loopback fixture")
                assert not err_queue,err_queue
                assert len(REPORT["webview2"])==6,REPORT["webview2"]
                assert all(x["pass"] for x in REPORT["actual_window"]),REPORT["actual_window"]
            finally:
                subprocess.run(["taskkill","/PID",str(proc.pid),"/T","/F"],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
                proc.wait(timeout=10);server.shutdown();server.server_close()
    except Exception as e:error=e;traceback.print_exc()
    finally:
        REPORT["result"]="pass" if error is None else "failed_or_incomplete"
        if error:REPORT["error"]=str(error)
        (OUT/"results.json").write_text(json.dumps(REPORT,indent=2),encoding="utf-8")
    if error:raise error
if __name__=="__main__":main()
