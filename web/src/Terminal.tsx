import { useEffect,useRef,useState } from "react";
import { Ghostty, Terminal, FitAddon } from "ghostty-web";
import wasmURL from "ghostty-web/ghostty-vt.wasm?url";
import { action,api,errText,type Job,type Poll,running } from "./api";
let ghostty:Promise<Ghostty>|undefined;
export default function JobTerminal({job,onError}:{job:Job;onError:(s:string)=>void}){
 const host=useRef<HTMLDivElement>(null);
 const [input,setInput]=useState("");const [status,setStatus]=useState("Loading Ghostty");const [busy,setBusy]=useState(false);
 useEffect(()=>{
  const controller=new AbortController();let terminal:Terminal|undefined;let fit:FitAddon|undefined;let timer:ReturnType<typeof setTimeout>|undefined;let cursor=0;let generation=0;
let sendQueue=Promise.resolve();let pendingInput="";let inputTimer:ReturnType<typeof setTimeout>|undefined;let resizeTimer:ReturnType<typeof setTimeout>|undefined;let live=running(job);
  const queue=(args:Record<string,unknown>)=>{sendQueue=sendQueue.then(async()=>{if(!controller.signal.aborted&&live)await action("job_control",{id:job.session_id,...args})}).catch(e=>{if(!controller.signal.aborted)onError(errText(e))})};
  const start=async()=>{
   try{
    ghostty??=Ghostty.load(wasmURL);
    const runtime=await ghostty;
    if(controller.signal.aborted||!host.current)return;
    terminal=new Terminal({ghostty:runtime,fontFamily:"ui-monospace, SFMono-Regular, Consolas, monospace",fontSize:13,scrollback:5000,theme:{background:"#0b0e13",foreground:"#dce3ef",cursor:"#9ab8ff"}});
    fit=new FitAddon();terminal.loadAddon(fit);await terminal.open(host.current);if(controller.signal.aborted){terminal.dispose();return}fit.fit();fit.observeResize();
if(job.pty){
     terminal.onData(data=>{if(!live||controller.signal.aborted)return;pendingInput+=data;if(inputTimer)clearTimeout(inputTimer);inputTimer=setTimeout(()=>{const input=pendingInput;pendingInput="";queue({action:"write",input})},20)});
     const resize=(rows:number,cols:number)=>{if(resizeTimer)clearTimeout(resizeTimer);resizeTimer=setTimeout(()=>queue({action:"resize",rows,cols}),150)};
     terminal.onResize(({rows,cols})=>resize(rows,cols));resize(terminal.rows,terminal.cols);
     terminal.focus();
    }
    const tick=async()=>{
     if(controller.signal.aborted||!terminal)return;
     try{
      const p=await api<Poll>("job?id="+encodeURIComponent(job.session_id)+"&cursor="+cursor,undefined,controller.signal);
      if(controller.signal.aborted)return;
      if(p.cursor_was_stale || (generation && p.generation!==generation)){terminal.reset();if(p.cursor_was_stale)terminal.write("\r\n[Older output was truncated]\r\n")}
      generation=p.generation;cursor=p.next_cursor;
if(p.output)terminal.write(job.pty?p.output:p.output.replace(/\r?\n/g,"\r\n"));
      live=["running","starting","restarting"].includes(p.status);
      setStatus(p.status+(p.exit_code!==undefined?" · exit "+p.exit_code:""));
      if(["running","starting","restarting"].includes(p.status))timer=setTimeout(tick,500);
     }catch(e){if(!controller.signal.aborted){setStatus(errText(e));timer=setTimeout(tick,2000)}}
    };
    await tick();
   }catch(e){if(!controller.signal.aborted)setStatus("Terminal unavailable: "+errText(e))}
  };
void start();return()=>{controller.abort();if(timer)clearTimeout(timer);if(inputTimer)clearTimeout(inputTimer);if(resizeTimer)clearTimeout(resizeTimer);fit?.dispose();terminal?.dispose()};
 },[job.session_id]);
 const send=async(e:React.FormEvent)=>{e.preventDefault();setBusy(true);try{await action("job_control",{action:"write",id:job.session_id,input:input+"\n"});setInput("")}catch(e){onError(errText(e))}finally{setBusy(false)}};
return <div className="terminal-panel"><div className="terminal-bar"><span className="terminal-brand"><span className="pulse"/> GHOSTTY <span className="muted">/ {job.pty?"PTY":"VT100"}</span></span><span>{status}</span></div><div ref={host} className="terminal-host"/>{!job.pty&&<form className="terminal-input" onSubmit={send}><input aria-label="Job stdin" value={input} onChange={e=>setInput(e.target.value)} placeholder="Send a line to job stdin…" disabled={!running(job)||busy}/><button disabled={!running(job)||busy||!input}>Send</button></form>}<div className="tiny muted">{job.pty?"Interactive PTY · click terminal to type · automatically resizes":"Pipe-mode retained process output and stdin"}</div></div>;
}
