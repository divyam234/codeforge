export type Activity = { id:number;session:string;client:string;tool:string;cwd:string;action?:string;argument_keys:string;status:string;started_at:number;duration_ms:number;input_bytes:number;output_bytes:number;job_id?:string };
export type Session = {id:string;client:string;cwd:string;first_seen:number;last_seen:number;calls:number;active:number};
export type Job = {session_id:string;pty?:boolean;expected_seconds?:number;name?:string;status:string;ready:boolean;restart:string;generation:number;command:string;cwd:string;started_at:string;finished_at?:string};
export type Task = {text:string;status:string;priority?:string};
export type Workspace = {id:string;path:string;last_used_at:number;mode:string;status:string;plan_id:string;title:string;markdown:string;todos:{phase:string;items?:Task[]}[]};
export type Subscription = {id:string;event:string;cwd:string;name?:string;active:boolean;verified:boolean;last_delivery_at?:string;last_error?:string;expires_at?:string};
export type Snapshot = {sessions:Session[];stats:{calls:number;active:number;errors:number};activity:Activity[];jobs:Job[]|null;workspaces:Workspace[];subscriptions:Subscription[];estimates:{cwd:string;name:string;average_ms:number;samples:number}[];task_estimates:{workspace_id:string;average_ms:number;samples:number}[];payload_capture:boolean;root:string;version:string;uptime_seconds:number;heap_bytes:number;goroutines:number};
export type Tool = {name:string;title:string;description:string;inputSchema:unknown;outputSchema:unknown;annotations:Record<string,unknown>};
export type Poll = {output:string;next_cursor:number;cursor_was_stale:boolean;generation:number;status:string;exit_code?:number;duration_ms:number};
export class APIError extends Error {constructor(public status:number,message:string){super(message)}}
export async function api<T>(path:string,body?:unknown,signal?:AbortSignal):Promise<T>{
 const response=await fetch("/dashboard/api/"+path,{method:body===undefined?"GET":"POST",credentials:"same-origin",signal,headers:body===undefined?{}:{"Content-Type":"application/json","X-CodeForge-Dashboard":"1"},body:body===undefined?undefined:JSON.stringify(body)});
 const data=await response.json().catch(()=>({error:"Invalid server response"}));
 if(!response.ok)throw new APIError(response.status,data.error||response.statusText);
 return data as T;
}
export async function action(name:string,args:Record<string,unknown>){
 const r=await api<{isError?:boolean;content?:{text?:string}[];structuredContent?:{result?:unknown}}>("action",{name,arguments:args});
 if(r.isError)throw new Error(r.content?.map(c=>c.text).join("\n")||"Tool execution failed");
 const result=r.structuredContent?.result;
 if(result && typeof result==="object" && "applied" in result && result.applied===false) throw new Error(JSON.stringify(result));
 return result;
}
export const running=(j:Job)=>["running","starting","restarting"].includes(j.status);
export const short=(s:string)=>s.length>28?s.slice(0,12)+"…"+s.slice(-10):s;
export const time=(ms:number)=>new Date(ms).toLocaleTimeString([], {hour:"2-digit",minute:"2-digit",second:"2-digit"});
export const duration=(ms:number)=>ms<1000?ms+" ms":ms<60000?(ms/1000).toFixed(1)+" s":Math.floor(ms/60000)+"m "+Math.floor(ms/1000%60)+"s";
export const errText=(e:unknown)=>e instanceof Error?e.message:String(e);
