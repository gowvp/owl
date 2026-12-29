"""Exact published binary local red + isolated Windows URL-injection candidate."""
import json, os, shutil, subprocess, threading, time, traceback, urllib.request, urllib.parse
from pathlib import Path
import windows_flv_wails as web
import windows_flv_preview as base

OUT=base.OUT
RECORD={"release":"v1.6.10","official_sha256":base.SHA,"scenarios":{}}
PORT=15123
ORIGIN=f"http://127.0.0.1:{PORT}"
SECRET="OwlSyntheticFixtureLocalOnly123"
DEVICE="34010000001110009001"
CHANNEL="34010000001320009001"
case="original-local"
local_probe=[]
foreign_probe=[]
foreign_done=threading.Event()
foreign_url=""
local_channel_id=None
def api(method,path,data=None,contenttype="application/json"):
    headers={"Authorization":"Bearer "+SECRET}
    if data is not None:
        headers["Content-Type"]=contenttype
        if not isinstance(data,bytes):data=json.dumps(data).encode()
    req=urllib.request.Request(ORIGIN+path,data=data,method=method,headers=headers)
    with urllib.request.urlopen(req,timeout=25) as response:
        raw=response.read()
        return json.loads(raw) if raw else {}
def prepare_stream(codec):
    global local_channel_id
    if codec not in ("h264","hevc"):raise ValueError("unknown codec")
    if local_channel_id:
        api("POST","/channels/"+local_channel_id+"/stop")
    api("POST","/simulator/stop")
    api("PUT","/simulator/config",{"Device":DEVICE,"Password":"","Transport":"UDP"})
    source=base.ROOT/f"{codec}.mp4"
    if not source.exists():base.cmd(["ffmpeg","-hide_banner","-loglevel","error","-y","-i",base.ROOT/f"{codec}.flv","-c","copy",source])
    boundary="fixture-owl-win-2026"
    payload=(f"--{boundary}\r\nContent-Disposition: form-data; name=\"video\"; filename=\"{codec}.mp4\"\r\nContent-Type: video/mp4\r\n\r\n").encode()+source.read_bytes()+f"\r\n--{boundary}--\r\n".encode()
    api("POST","/simulator/video",payload,f"multipart/form-data; boundary={boundary}")
    status=api("GET","/simulator")
    if codec=="h264":api("POST","/simulator/channel",{"Event":"ADD","ID":CHANNEL,"Name":"Windows quadrant fixture"})
    api("POST","/simulator/start")
    deadline=time.monotonic()+20
    while time.monotonic()<deadline:
        devices=api("GET","/devices").get("items",[])
        channels=api("GET","/channels").get("items",[])
        dev=next((d for d in devices if d.get("device_id")==DEVICE and d.get("is_online")),None)
        ch=next((c for c in channels if c.get("channel_id")==CHANNEL and c.get("is_online")),None)
        if dev and ch:
            local_channel_id=ch["id"]
            return local_channel_id
        time.sleep(.5)
    raise RuntimeError("local Owl simulator did not register actual SIP device/channel")
class Handler(web.Handler):
    def end_headers(self):
        if self.headers.get("Origin")==ORIGIN:
            self.send_header("Access-Control-Allow-Origin",ORIGIN)
        super().end_headers()
    def do_GET(self):
        if self.path.startswith("/fixture/setup?"):
            try:
                codec=urllib.parse.parse_qs(urllib.parse.urlsplit(self.path).query)["codec"][0]
                data=json.dumps({"id":prepare_stream(codec),"auth":SECRET}).encode()
                self.send_response(200);self.send_header("Content-Type","application/json");self.send_header("Content-Length",str(len(data)));self.end_headers();self.wfile.write(data)
            except Exception as e:
                web.err_queue.append("local real simulator fixture setup failed: "+str(e));web.done.set();self.send_error(500)
        elif self.path.startswith("/web"):
            # Remote candidate uses two document generations: initial page
            # => reload => real test, proving per-document JS injection.
            auto=web.AUTO.replace('const dialog=document.querySelector', '''if(!sessionStorage.getItem("owl-test-reloaded")) {
              sessionStorage.setItem("owl-test-reloaded","yes");location.reload();return;
            }
            const dialog=document.querySelector''')
            b=(base.HTML+auto).encode()
            self.send_response(200);self.send_header("Content-Type","text/html; charset=utf-8");self.send_header("Content-Length",str(len(b)));self.end_headers();self.wfile.write(b)
        else:super().do_GET()
    def do_POST(self):
        if self.path=="/fixture/local-probe":
            data=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            local_probe.append(data);print("OFFICIAL LOCAL PROBE",data,flush=True)
            web.done.set();self.send_response(200);self.send_header("Content-Length","0");self.end_headers()
        else:super().do_POST()

class ForeignHandler(base.BaseHTTPRequestHandler):
    def log_message(self,*args): pass
    def do_GET(self):
        html="""<!doctype html><title>unconfigured fixture origin</title><script>setTimeout(async()=>{await fetch('/result',{method:'POST',body:JSON.stringify({bridge:typeof window.owlNativePlayer,marker:typeof window.__owlWindowsURLScript})})},2000)</script>"""
        data=html.encode()
        self.send_response(200);self.send_header("Content-Type","text/html");self.send_header("Content-Length",str(len(data)));self.end_headers();self.wfile.write(data)
    def do_POST(self):
        foreign_probe.append(json.loads(self.rfile.read(int(self.headers["Content-Length"]))))
        foreign_done.set();self.send_response(200);self.send_header("Content-Length","0");self.end_headers()
def reset():
    web.done.clear();web.err_queue.clear()
    web.REPORT["webview2"]=[];web.REPORT["actual_window"]=[]
def launch(exe,label):
    log=(OUT/f"{label}.stderr.log").open("wb")
    proc=subprocess.Popen([str(exe)],cwd=exe.parent,stdout=log,stderr=log)
    web.pid=proc.pid
    return proc,log
def stop(proc,log):
    subprocess.run(["taskkill","/PID",str(proc.pid),"/T","/F"],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
    proc.wait(timeout=10);log.close();time.sleep(2)
def copy_package(exe,name,candidate=None):
    target=base.ROOT/name
    shutil.copytree(exe.parent,target)
    result=target/"owl.exe"
    if candidate:shutil.copy2(candidate,result)
    return result
def configure_local(exe,html):
    cfg=exe.parent/"configs";cfg.mkdir(exist_ok=True)
    (cfg/"config.toml").write_text(f'''[Server]
Username = "windows_fixture"
Password = "local-only-fixture-password"
[Server.HTTP]
Port = {PORT}
APISecret = "{SECRET}"
[Server.AI]
Disabled = true
[Server.Recording]
Disabled = true
[Sip]
Host = "127.0.0.1"
Port = 15060
Password = ""
[Media]
Engine = "go-zlm"
IP = "127.0.0.1"
HTTPPort = 18080
WebHookIP = "127.0.0.1"
SDPIP = "localhost"
PreviewDisabled = true
''')
    (exe.parent/"www"/"index.html").write_text(html,encoding="utf-8")
def prefix_images(label):
    for p in OUT.glob("wails-*.png"):p.rename(OUT/f"{label}-{p.name}")
def remote(exe,url):
    reset()
    cfg=exe.parent/"configs";cfg.mkdir(exist_ok=True)
    (cfg/"desktop.json").write_text(json.dumps({"mode":"remote","address":url}))
    proc,log=launch(exe,"candidate-remote")
    try:
        assert web.done.wait(120),"candidate remote test timeout"
        assert not web.err_queue,web.err_queue
        assert len(web.REPORT["webview2"])==6,web.REPORT["webview2"]
        # Navigate to an unconfigured local origin in same Wails window
        # from the page fixture (the foreign origin must not receive bridge).
        assert foreign_done.wait(15),"foreign-origin fixture did not report"
        assert foreign_probe==[{"bridge":"undefined","marker":"undefined"}],foreign_probe
    finally:
        RECORD["scenarios"]["candidate-remote"]={"canvas":web.REPORT["webview2"],"window":web.REPORT["actual_window"],"errors":list(web.err_queue),"foreign_origin":foreign_probe}
        prefix_images("remote")
        stop(proc,log)
def local(exe,url):
    reset()
    local_html=base.HTML.replace('window.selectFixture=async codec=>{const j=await(await fetch(\'/channels/\'+codec+\'/play?streamnumber=0\',{method:\'POST\'})).json();', '''window.selectFixture=async codec=>{
      const setup=await(await fetch("REPORT_URL/fixture/setup?codec="+codec)).json();
      const response=await fetch('/channels/'+setup.id+'/play?streamnumber=0',{method:'POST',headers:{Authorization:'Bearer '+setup.auth}});
      const j=await response.json();
      if(!response.ok||!Array.isArray(j.items)||!j.items.length)throw Error('Local Owl play HTTP '+response.status+': '+(j.msg||j.message||'missing playback items'));'''.replace("REPORT_URL",url))
    local_html=local_html.replace("j.items[0].webrtc;","(j.items[0].webrtc||j.items[0].flv);")
    auto=web.AUTO.replace('fetch(path,{method:"POST",headers:{"Content-Type":"application/json"}','fetch("'+url+'"+path,{method:"POST",headers:{"Content-Type":"text/plain"}')
    configure_local(exe,local_html+auto)
    proc,log=launch(exe,"candidate-local")
    try:
        assert web.done.wait(160),"candidate local test timeout"
        assert not web.err_queue,web.err_queue
        assert len(web.REPORT["webview2"])==6,web.REPORT["webview2"]
    finally:
        RECORD["scenarios"]["candidate-local"]={"canvas":web.REPORT["webview2"],"window":web.REPORT["actual_window"],"errors":list(web.err_queue)}
        prefix_images("local")
        stop(proc,log)
def main():
    errors=[]
    exe,_=base.download();base.generate()
    candidate=Path(os.environ["OWL_WINDOWS_CANDIDATE"]).resolve()
    assert candidate.is_file()
    # Only the test binary is replaced; official DLLs, Web static data and
    # helpers untouched except for deliberate temporary local fixture index.
    import hashlib
    RECORD["candidate_exe_sha256"]=hashlib.sha256(candidate.read_bytes()).hexdigest()
    server=base.ThreadingHTTPServer(("127.0.0.1",0),Handler)
    foreign=base.ThreadingHTTPServer(("127.0.0.1",0),ForeignHandler)
    threading.Thread(target=server.serve_forever,daemon=True).start()
    threading.Thread(target=foreign.serve_forever,daemon=True).start()
    url=f"http://127.0.0.1:{server.server_port}"
    foreign_url=f"http://127.0.0.1:{foreign.server_port}/"
    # After remote test's own done report, navigate to an unconfigured origin.
    web.AUTO=web.AUTO.replace('await post("/fixture/done",{pass:true});', 'await post("/fixture/done",{pass:true});location.assign('+json.dumps(foreign_url)+');')
    try:
        if not os.environ.get("OWL_WINDOWS_LOCAL_ONLY"):
            original=copy_package(exe,"original-local")
            reset()
            html=base.HTML+'''<script>(async()=>{await new Promise(r=>setTimeout(r,12000));await fetch("REPORT_URL/fixture/local-probe",{method:"POST",headers:{"Content-Type":"text/plain"},body:JSON.stringify({bridge:typeof window.owlNativePlayer,ua:navigator.userAgent,location:location.origin,dpr:devicePixelRatio})})})()</script>'''.replace("REPORT_URL",url)
            configure_local(original,html)
            p,l=launch(original,"official-local")
            try:
                assert web.done.wait(45),"official local page did not report"
                assert len(local_probe)==1 and local_probe[0]["bridge"]=="undefined",local_probe
                RECORD["scenarios"]["official-local-red"]=local_probe
            except Exception as e:errors.append("official-local-red: "+str(e))
            finally:stop(p,l)
            try:remote(copy_package(exe,"candidate-remote",candidate),url)
            except Exception as e:errors.append("candidate-remote: "+str(e));traceback.print_exc()
        # Don't navigate local scenario away to the separate origin afterwards.
        web.AUTO=web.AUTO.replace('location.assign('+json.dumps(foreign_url)+');','')
        try:local(copy_package(exe,"candidate-local",candidate),url)
        except Exception as e:errors.append("candidate-local: "+str(e));traceback.print_exc()
        # Separate real canvas and OS-composited screenshot acceptance.
        names=("candidate-local",) if os.environ.get("OWL_WINDOWS_LOCAL_ONLY") else ("candidate-remote","candidate-local")
        for name in names:
            windows=RECORD["scenarios"].get(name,{}).get("window",[])
            if len(windows)!=6 or not all(x.get("pass") for x in windows):
                errors.append(name+": real HWND screenshot evidence incomplete")
    finally:
        server.shutdown();server.server_close();foreign.shutdown();foreign.server_close()
        RECORD["scope"]="local-only supplemental" if os.environ.get("OWL_WINDOWS_LOCAL_ONLY") else "local and remote"
        RECORD["errors"]=errors;RECORD["result"]="pass" if not errors else "failed_or_incomplete"
        (OUT/"candidate-results.json").write_text(json.dumps(RECORD,indent=2),encoding="utf-8")
    if errors:raise RuntimeError(errors)
if __name__=="__main__":main()
