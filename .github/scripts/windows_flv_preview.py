"""Windows hosted runner: public v1.6.10 binary, local synthetic quadrants only."""
import hashlib, json, os, queue, socket, struct, subprocess, threading, time, traceback, urllib.request, zipfile
from pathlib import Path
from http.server import ThreadingHTTPServer, BaseHTTPRequestHandler
from PIL import Image, ImageDraw
from playwright.sync_api import sync_playwright

OUT=Path(os.environ.get("OWL_WIN_EVIDENCE","windows-flv-evidence")).resolve()
OUT.mkdir(parents=True,exist_ok=True)
ROOT=OUT.parent/"owl-win-release-fixture"
ROOT.mkdir(exist_ok=True)
RELEASE="https://github.com/gowvp/owl/releases/download/v1.6.10/owl-desktop-windows-amd64.zip"
SHA="0120106422f217907287cc25ddebacd28d3a113e6d34102df87e7e0d428d5810"
REPORT={"release":"v1.6.10","source_commit":"031806641cf9fffc7b35d85613ccf238e40c7145","zip_sha256":SHA,"environment":"GitHub hosted Windows VM; not a physical graphics workstation","native":[],"webview2":[],"edge_fallback":[]}
COLORS=((255,0,0),(0,255,0),(0,0,255),(255,255,0))
POINTS=((.15,.15),(.85,.15),(.15,.85),(.85,.85))
def check_pixels(points):
    for pixel, expected in zip(points,COLORS):
        assert all(abs(int(p)-c)<=65 for p,c in zip(pixel[:3],expected)), (points,COLORS)
def rgba_image(frame,w,h): return Image.frombytes("RGBA",(w,h),frame)
def sample(im): return [im.getpixel((int(im.width*x),int(im.height*y))) for x,y in POINTS]
def cmd(args,timeout=120): return subprocess.check_output([str(x) for x in args],stderr=subprocess.STDOUT,timeout=timeout)
def download():
    archive=ROOT/"release.zip"
    urllib.request.urlretrieve(RELEASE,archive)
    assert hashlib.sha256(archive.read_bytes()).hexdigest()==SHA, "official release ZIP digest mismatch"
    dst=ROOT/"unpacked"; dst.mkdir()
    with zipfile.ZipFile(archive) as z:
        for n in z.namelist(): assert (dst/n).resolve().is_relative_to(dst.resolve())
        z.extractall(dst)
    exes=list(dst.rglob("owl.exe")); assert len(exes)==1, exes
    exe=exes[0]; player=exe.parent/"player"; assert player.is_dir()
    REPORT["official_exe_sha256"]=hashlib.sha256(exe.read_bytes()).hexdigest()
    return exe,player
def generate():
    image=Image.new("RGB",(1920,1080))
    draw=ImageDraw.Draw(image)
    for box,color in zip(((0,0,959,539),(960,0,1919,539),(0,540,959,1079),(960,540,1919,1079)),COLORS):draw.rectangle(box,fill=color)
    image.save(ROOT/"quadrants.png")
    (OUT/"source-quadrants.png").write_bytes((ROOT/"quadrants.png").read_bytes())
    for codec,encoder in (("h264","libx264"),("hevc","libx265")):
        f=ROOT/f"{codec}.flv"
        extra=["-preset","ultrafast"]+ (["-x265-params","pools=2:frame-threads=1:log-level=error"] if codec=="hevc" else [])
        cmd(["ffmpeg","-hide_banner","-loglevel","error","-y","-loop","1","-i",ROOT/"quadrants.png","-t","18","-r","25","-c:v",encoder,*extra,"-g","25","-pix_fmt","yuv420p","-an","-f","flv",f])
        info=json.loads(cmd(["ffprobe","-v","error","-show_entries","stream=codec_name,width,height","-of","json",f]))
        assert info["streams"]==[{"codec_name":codec,"width":1920,"height":1080}], info
        REPORT.setdefault("fixture",{})[codec]={"probe":info,"sha256":hashlib.sha256(f.read_bytes()).hexdigest()}

class Handler(BaseHTTPRequestHandler):
    def log_message(self,*args):pass
    def do_GET(self):
        path=self.path.split("?")[0]
        if path.startswith("/proxy/sms/") and path.endswith(".flv"):
            codec=Path(path).stem
            if codec not in ["h264","hevc"]:return self.send_error(404)
            raw=(ROOT/f"{codec}.flv").read_bytes()
            self.send_response(200); self.send_header("Content-Type","video/x-flv"); self.send_header("Content-Length",str(len(raw)));self.end_headers()
            try:self.wfile.write(raw)
            except (ConnectionResetError,BrokenPipeError):pass
        elif path.startswith("/web"):
            body=HTML.encode()
            self.send_response(200);self.send_header("Content-Type","text/html; charset=utf-8");self.send_header("Content-Length",str(len(body)));self.end_headers();self.wfile.write(body)
        else:self.send_error(404)
    def do_POST(self):
        if self.path.startswith("/channels/") and "/play" in self.path:
            codec="hevc" if "/hevc/" in self.path else "h264"
            base=f"http://127.0.0.1:{self.server.server_port}"
            data=json.dumps({"items":[{"flv":base+f"/proxy/sms/{codec}.flv?token=fixture-only","webrtc":base+f"/{codec}-unavailable-webrtc"}]}).encode()
            self.send_response(200);self.send_header("Content-Type","application/json");self.send_header("Content-Length",str(len(data)));self.end_headers();self.wfile.write(data)
        else:self.send_error(404)
HTML="""<!doctype html><meta charset=utf-8><title>Owl Windows FLV quadrant fixture</title>
<style>body{font:16px Arial;padding:20px;background:#dfe3e8} #video-box{position:relative;width:420px;height:236px;background:#000} video{display:block;width:100%;height:100%} input{width:450px} button{padding:8px} </style>
<h2>Windows Owl native-player verification / synthetic fixture</h2>
<div role="dialog" data-state="open"><div id="video-box"><video muted playsinline></video></div>
<div><div><button>WebRTC</button><button>FLV</button><button>RTSP</button><button>RTMP</button></div><input readonly id="link"></div></div>
<script>window.selectFixture=async codec=>{const j=await(await fetch('/channels/'+codec+'/play?streamnumber=0',{method:'POST'})).json();document.querySelector('#link').value=j.items[0].webrtc;return true};</script>"""
def native(exe,player,base,codec,width):
    errorlog=OUT/f"native-{codec}-{width}.stderr.log"; q=queue.Queue(1)
    with errorlog.open("wb") as err:
        proc=subprocess.Popen([str(exe),"--mpv-player",str(player)],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=err,cwd=exe.parent)
        try:
            def read():
                try:
                    ready=json.loads(proc.stdout.readline()); assert ready["ready"],ready
                    w,h=ready["width"],ready["height"]; assert (w,h)==(width//16*16,width//16*16*9//16)
                    for _ in range(100):
                        header=proc.stdout.read(4); assert len(header)==4
                        n=struct.unpack(">I",header)[0]; assert n==w*h*4,n
                        frame=proc.stdout.read(n); assert len(frame)==n
                        im=rgba_image(frame,w,h); pixels=sample(im)
                        try:
                            check_pixels(pixels)
                            assert all(p[3]==255 for p in pixels)
                        except AssertionError:continue
                        im.save(OUT/f"native-{codec}-{width}.png")
                        q.put({"codec":codec,"dimensions":[w,h],"pixels":[list(p) for p in pixels],"pass":True});return
                    raise AssertionError("no correctly rendered four-quadrant frame")
                except Exception as e:q.put(e)
            proc.stdin.write((json.dumps({"url":base+f"/proxy/sms/{codec}.flv?token=fixture-only","protocol":"FLV","width":width})+"\n").encode());proc.stdin.flush()
            threading.Thread(target=read,daemon=True).start()
            result=q.get(timeout=30)
            if isinstance(result,Exception):raise result
            REPORT["native"].append(result);print("NATIVE PASS",result,flush=True)
        finally:
            proc.stdin.close()
            try:proc.wait(timeout=3)
            except subprocess.TimeoutExpired:proc.kill();proc.wait(timeout=10)

def port():
    with socket.socket() as s:s.bind(("127.0.0.1",0));return s.getsockname()[1]
def screenshot_check(page,codec,label,bucket):
    page.wait_for_function("""() => {let c=document.querySelector('.owl-inline-player canvas:not([hidden])'); if(!c)return false;
    let x=c.getContext('2d'); let points=[[.15,.15],[.85,.15],[.15,.85],[.85,.85]].map(([u,v])=>Array.from(x.getImageData(Math.floor(c.width*u),Math.floor(c.height*v),1,1).data));let colors=[[255,0,0],[0,255,0],[0,0,255],[255,255,0]];return points.every((p,i)=>colors[i].every((v,j)=>Math.abs(v-p[j])<=65));}""",timeout=25000)
    canvas=page.locator(".owl-inline-player canvas:not([hidden])")
    data=canvas.evaluate("""c=>({width:c.width,height:c.height,rect:{width:c.getBoundingClientRect().width,height:c.getBoundingClientRect().height},dpr:devicePixelRatio,pixels:[[.15,.15],[.85,.15],[.15,.85],[.85,.85]].map(([x,y])=>Array.from(c.getContext('2d').getImageData(Math.floor(c.width*x),Math.floor(c.height*y),1,1).data)), expanded:!!document.fullscreenElement||c.parentElement.classList.contains('owl-inline-expanded')})""")
    check_pixels(data["pixels"])
    dest=OUT/f"{bucket}-{codec}-{label}.png";canvas.screenshot(path=dest,timeout=10000)
    # CSS object-fit may letterbox, verify four visible screenshot samples
    # within the centered fitted 16:9 video, not only backing canvas pixels.
    im=Image.open(dest).convert("RGB"); scale=min(im.width/data["width"],im.height/data["height"])
    fitw=data["width"]*scale; fith=data["height"]*scale
    displayed=[im.getpixel((int((im.width-fitw)/2+x*fitw),int((im.height-fith)/2+y*fith))) for x,y in POINTS]
    check_pixels(displayed)
    data.update({"codec":codec,"scenario":label,"screenshot_pixels":displayed,"pass":True})
    REPORT[bucket].append(data);print(bucket.upper(),"PASS",codec,label,data,flush=True)

def actual_webview(exe,base):
    cfg=exe.parent/"configs";cfg.mkdir(exist_ok=True)
    (cfg/"desktop.json").write_text(json.dumps({"mode":"remote","address":base}))
    debug=port(); env=os.environ.copy();env["WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS"]=f"--remote-debugging-port={debug}"
    with (OUT/"wails.stderr.log").open("wb") as logs:
        proc=subprocess.Popen([str(exe)],cwd=exe.parent,env=env,stdout=logs,stderr=logs)
        try:
            endpoint=f"http://127.0.0.1:{debug}"
            until=time.monotonic()+55
            while time.monotonic()<until:
                try:
                    version=json.loads(urllib.request.urlopen(endpoint+"/json/version",timeout=1).read())
                    REPORT["webview2_browser"]=version["Browser"];break
                except Exception:time.sleep(1)
            else:raise RuntimeError("WebView2 CDP unavailable on hosted runner")
            with sync_playwright() as pw:
                browser=pw.chromium.connect_over_cdp(endpoint,timeout=30000)
                context=browser.contexts[0]
                page=next((p for p in context.pages if base in p.url),None)
                if page is None:raise RuntimeError("official Owl WebView2 target not found")
                page.wait_for_function("typeof window.owlNativePlayer === 'object'",timeout=10000)
                # No bridge substitute: the actual exe injects and starts its own child.
                session=context.new_cdp_session(page)
                for codec,dpr in (("h264",1.25),("hevc",2)):
                    session.send("Emulation.setDeviceMetricsOverride",{"width":1000,"height":760,"deviceScaleFactor":dpr,"mobile":False})
                    page.goto(base+"/web/",wait_until="domcontentloaded")
                    page.wait_for_function("typeof window.owlNativePlayer === 'object'")
                    page.evaluate("c=>window.selectFixture(c)",codec)
                    page.get_by_role("button",name="FLV",exact=True).click()
                    screenshot_check(page,codec,"small","webview2")
                    # Live resizing and native canvas fullscreen; keep the same session.
                    page.evaluate("document.querySelector('#video-box').style.cssText='position:relative;width:780px;height:438px;background:#000'")
                    screenshot_check(page,codec,"resized","webview2")
                    page.locator(".owl-inline-player").hover()
                    page.get_by_role("button",name="全屏",exact=True).click()
                    screenshot_check(page,codec,"fullscreen","webview2")
                    assert REPORT["webview2"][-1]["expanded"],"fullscreen not active"
                browser.close()
        finally:
            subprocess.run(["taskkill","/PID",str(proc.pid),"/T","/F"],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
            proc.wait(timeout=10)

def edge_fallback(base):
    # Explicitly not end-to-end native WebView2. Actual Edge renders untouched
    # Owl's native-player adapter with the real Windows native RGBA frame
    # files captured above; this transport shim is not the production bridge.
    adapter=Path(__file__).resolve().parents[2]/"desktop/frontend/native-player.js"
    import base64
    with sync_playwright() as pw:
        browser=pw.chromium.launch(channel="msedge",headless=True)
        try:
            for codec,dpr in (("h264",1.25),("hevc",2)):
                page=browser.new_page(viewport={"width":1000,"height":760},device_scale_factor=dpr)
                page.goto(base+"/web/",wait_until="domcontentloaded")
                im=Image.open(OUT/f"native-{codec}-640.png").convert("RGBA")
                payload=base64.b64encode(im.tobytes()).decode()
                page.evaluate("""([raw,w,h])=>{const pixels=Uint8Array.from(atob(raw),c=>c.charCodeAt(0)); window.owlNativePlayer={play:async()=>({width:w,height:h}), control:async()=>({}), frames:async()=>new ReadableStream({start(c){c.enqueue(pixels)}}), stop:async()=>({}), status:async()=>({})}; }""",[payload,im.width,im.height])
                page.add_script_tag(path=adapter)
                page.evaluate("c=>window.selectFixture(c)",codec)
                page.get_by_role("button",name="FLV",exact=True).click()
                screenshot_check(page,codec,"small","edge_fallback")
                page.evaluate("document.querySelector('#video-box').style.cssText='position:relative;width:780px;height:438px;background:#000'")
                screenshot_check(page,codec,"resized","edge_fallback")
                page.locator(".owl-inline-player").hover()
                page.get_by_role("button",name="全屏",exact=True).click()
                screenshot_check(page,codec,"fullscreen","edge_fallback")
                assert REPORT["edge_fallback"][-1]["expanded"]
                page.close()
        finally:browser.close()

def main():
    error=None
    try:
        exe,player=download();generate()
        server=ThreadingHTTPServer(("127.0.0.1",0),Handler)
        threading.Thread(target=server.serve_forever,daemon=True).start()
        base=f"http://127.0.0.1:{server.server_port}"
        try:
            for codec in ("h264","hevc"):
                for w in (320,512,640,960,1280):native(exe,player,base,codec,w)
            try:actual_webview(exe,base)
            except Exception as e:
                REPORT["webview2_error"]=str(e);traceback.print_exc()
                error=e
                try:edge_fallback(base)
                except Exception as fallback:
                    REPORT["edge_fallback_error"]=str(fallback);traceback.print_exc()
            finally:server.shutdown()
        finally:server.server_close()
    except Exception as e:error=e;traceback.print_exc()
    finally:
        REPORT["result"]="pass" if error is None else "failed_or_incomplete"
        if error:REPORT["error"]=str(error)
        (OUT/"results.json").write_text(json.dumps(REPORT,indent=2),encoding="utf-8")
    if error:raise error
if __name__=="__main__":main()
