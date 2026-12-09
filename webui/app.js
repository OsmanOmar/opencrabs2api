"use strict";
const $ = id => document.getElementById(id);
let key = sessionStorage.getItem("opencrabs2api.key") || "";
let controller = null, busy = false, polling = false;
function notice(message) { $("notice").textContent = message; $("notice").hidden = false; clearTimeout(notice.timer); notice.timer = setTimeout(() => $("notice").hidden = true, 6000); }
async function api(path, options = {}) {
  const response = await fetch(path, {...options, headers: {"Content-Type": "application/json", "Authorization": `Bearer ${key}`, ...options.headers}});
  if (!response.ok) { let message = `HTTP ${response.status}`, kind = ""; try { const error = (await response.json()).error; message = error?.message || message; kind = error?.type || ""; } catch {} if (response.status === 401 && kind === "authentication_error") logout(); throw new Error(message); }
  return response;
}
function logout() { key = ""; sessionStorage.removeItem("opencrabs2api.key"); controller?.abort(); $("dashboard").hidden = true; $("login").hidden = false; $("logout").hidden = true; }
function render(data) {
  $("requests").textContent = data.requests.toLocaleString(); $("active").textContent = data.active;
  $("input-tokens").textContent = data.input_tokens.toLocaleString(); $("output-tokens").textContent = data.output_tokens.toLocaleString(); $("failures").textContent = data.failures;
  $("connection").textContent = data.catalog.last_error ? "模型目录刷新失败" : "服务已连接 · 直连";
  $("base-url").textContent = location.origin + "/v1"; $("upstream").textContent = data.base_url;
  $("credential").textContent = ({opencrabs_home:"本机 OpenCrabs 安装",environment:"环境变量",install_token:"自动申请的安装 token"})[data.credential_source] || "尚未就绪";
  $("catalog-source").textContent = ({live:"实时上游",cache:"本地缓存",fallback:"默认备用列表"})[data.catalog.source] || data.catalog.source;
  $("catalog-error").textContent = data.catalog.last_error || "模型列表每 5 分钟自动刷新。";
  $("uptime").textContent = `${Math.floor(data.uptime_seconds / 3600)}h ${Math.floor(data.uptime_seconds % 3600 / 60)}m`;
  const ids = data.models.data.map(m => m.id); const current = $("model").value;
  if (JSON.stringify(ids) !== JSON.stringify([...$("model").options].map(o=>o.value))) {
    $("model").replaceChildren(...ids.map(id=>new Option(id,id)));
    if (ids.includes(current)) $("model").value = current; else if(ids.includes(data.default_model)) $("model").value = data.default_model;
  }
  $("log-rows").replaceChildren(...data.recent_requests.slice(0,15).map(entry => {
    const row = document.createElement("tr"); const values = [new Date(entry.time).toLocaleTimeString(),entry.path,entry.model || "—",String(entry.status),`${(entry.duration_ms/1000).toFixed(2)}s`];
    values.forEach((value,i) => { const cell = document.createElement("td"); cell.textContent = value; if(i===3) cell.className = entry.status < 400 ? "ok" : "bad"; row.append(cell); }); return row;
  }));
  $("empty-logs").hidden = data.recent_requests.length > 0;
}
async function refresh() { if(!key || polling) return; polling=true; try {render(await (await api("/admin/status")).json());} finally {polling=false;} }
async function connect() { await refresh(); sessionStorage.setItem("opencrabs2api.key",key); $("key").value=""; $("login").hidden=true; $("dashboard").hidden=false; $("logout").hidden=false; }
$("login-form").addEventListener("submit",async event=>{event.preventDefault();key=$("key").value.trim();try{await connect();}catch(error){notice(error.message);}});
$("logout").addEventListener("click",logout);
$("copy-url").addEventListener("click",async()=>{try{await navigator.clipboard.writeText(location.origin+"/v1");notice("API 地址已复制");}catch{notice("无法访问剪贴板，请手动复制地址");}});
$("refresh").addEventListener("click",async()=>{ $("refresh").disabled=true;try{render(await(await api("/admin/models/refresh",{method:"POST",body:"{}"})).json());notice("模型列表已更新");}catch(error){notice(error.message);}finally{$("refresh").disabled=false;}});
$("stop").addEventListener("click",()=>controller?.abort());
$("chat-form").addEventListener("submit",async event=>{
  event.preventDefault();if(busy)return;busy=true;controller=new AbortController();$("send").disabled=true;$("stop").hidden=false;$("answer-area").hidden=false;$("answer").textContent="";$("reasoning").textContent="";$("reasoning-area").hidden=true;$("chat-state").textContent="等待模型响应…";
  let reader;
  try {
    const response=await api("/v1/chat/completions",{method:"POST",signal:controller.signal,body:JSON.stringify({model:$("model").value,messages:[{role:"user",content:$("prompt").value}],stream:true,max_tokens:2048})});
    reader=response.body.getReader();const decoder=new TextDecoder();let buffer="",doneEvent=false;
    function frame(text) {
      const data=text.split("\n").filter(line=>line.startsWith("data:")).map(line=>line.slice(5).trimStart()).join("\n");if(!data)return;
      if(data==="[DONE]"){doneEvent=true;return;}
      const item=JSON.parse(data);if(item.error)throw new Error(item.error.message||"上游流式错误");
      for(const choice of item.choices||[]){const delta=choice.delta||{};if(delta.content)$("answer").textContent+=delta.content;if(delta.reasoning_content){$("reasoning-area").hidden=false;$("reasoning").textContent+=delta.reasoning_content;}}
      $("chat-state").textContent="正在接收…";
    }
    while(true){const {done,value}=await reader.read();buffer+=decoder.decode(value||new Uint8Array(),{stream:!done});let match;while((match=/\r?\n\r?\n/.exec(buffer))){frame(buffer.slice(0,match.index).replace(/\r\n/g,"\n"));buffer=buffer.slice(match.index+match[0].length);}if(done)break;}
    if(buffer.trim())frame(buffer);if(!doneEvent)throw new Error("响应意外结束，未收到完成标记");$("chat-state").textContent="响应完成";
  } catch(error){if(error.name==="AbortError")$("chat-state").textContent="已停止";else{$("chat-state").textContent=error.message;notice(error.message);}await reader?.cancel().catch(()=>{});}
  finally{reader?.releaseLock();busy=false;controller=null;$("send").disabled=false;$("stop").hidden=true;refresh().catch(()=>{});}
});
setInterval(()=>{if(!document.hidden)refresh().catch(error=>$("connection").textContent=error.message);},5000);
if(key)connect().catch(error=>{logout();notice(error.message);});
