'use strict';
const $ = id => document.getElementById(id);
let token = '', snapshot = null, chosen = '', busy = false;
const text = (tag, value, className) => { const el = document.createElement(tag); el.textContent = value; if (className) el.className = className; return el; };
const key = e => e.node + '/' + e.check.id;
const milliseconds = value => value < 1 ? value.toFixed(2) : value.toFixed(1);
const clock = value => new Date(value).toLocaleTimeString([], {hour:'2-digit', minute:'2-digit', second:'2-digit'});
async function api(path) {
  const response = await fetch(path, {headers: token ? {Authorization:'Bearer ' + token} : {}, cache:'no-store', signal:AbortSignal.timeout(10000)});
  if (response.status === 401) { $('login').hidden = false; throw new Error('需要看板令牌，或令牌不正确。'); }
  if (!response.ok) throw new Error('控制端返回 HTTP ' + response.status);
  return response.json();
}
function status(entry) {
  if (!entry.latest) return ['等待数据', 'muted'];
  if (entry.stale) return ['数据过期', 'stale'];
  return entry.latest.success ? ['正常', 'ok'] : ['异常', 'fail'];
}
function setMetric(id, value, suffix = '') { const el = $(id); el.replaceChildren(text('span', value)); if (suffix) el.append(text('em', suffix)); }
function render() {
  const entries = snapshot.entries;
  const fresh = entries.filter(e => e.latest && !e.stale);
  const active = new Set(fresh.map(e => e.node));
  const passed = fresh.filter(e => e.latest.success).length;
  setMetric('check-count', snapshot.checks);
  setMetric('node-count', active.size, '/ ' + snapshot.nodes.length);
  setMetric('pass-count', passed, '/ ' + entries.length);
  setMetric('latency', fresh.length ? milliseconds(fresh.reduce((sum,e) => sum + e.latest.duration_ms,0)/fresh.length) : '—', 'ms');
  $('node-detail').textContent = '最近有检测数据的节点 / 已配置节点';
  $('pass-detail').textContent = (fresh.length - passed) + ' 项异常 · ' + (entries.length - fresh.length) + ' 项等待或过期';
  const oldNode = $('node-filter').value;
  const options = [new Option('全部节点', '')].concat(snapshot.nodes.map(n => new Option(n,n)));
  $('node-filter').replaceChildren(...options); $('node-filter').value = oldNode;
  const filtered = entries.filter(e => (!$('node-filter').value || e.node === $('node-filter').value) && (!$('type-filter').value || e.check.kind === $('type-filter').value));
  $('row-count').textContent = filtered.length;
  const tbody = $('checks-body'); tbody.replaceChildren();
  $('empty').hidden = filtered.length > 0;
  $('empty').textContent = entries.length ? '当前筛选条件没有匹配项。' : '还没有配置节点。请启用本地检测或配置远程节点令牌。';
  for (const entry of filtered) {
    const row = document.createElement('tr'); row.className = key(entry) === chosen ? 'selected' : '';
    const name = text('td', entry.check.name); name.append(text('span',entry.check.target,'target')); row.append(name);
    const kind = document.createElement('td'); kind.append(text('span',entry.check.kind.toUpperCase(),'kind')); row.append(kind);
    row.append(text('td',entry.node,'node'));
    const [label,cls] = status(entry), state = document.createElement('td'); state.append(text('span',label,'pill '+cls)); row.append(state);
    row.append(text('td',entry.latest ? milliseconds(entry.latest.duration_ms)+' ms' : '—'));
    const rate = text('td',entry.samples ? entry.success_rate.toFixed(1)+'%' : '—','rate'+(entry.success_rate<99?' low':'')); rate.title='最近保留的 '+entry.samples+' 条检测记录，不是固定时间段 SLA'; row.append(rate);
    row.append(text('td',entry.latest ? clock(entry.latest.started_at) : '尚无数据','time'));
    const action = document.createElement('td'), button = text('button','查看 →','row-action'); button.type='button'; button.setAttribute('aria-label','查看 '+entry.check.name+' 在 '+entry.node+' 的记录'); action.append(button); row.append(action);
    row.addEventListener('click',() => { chosen=key(entry);render();detail(entry).catch(showError); }); tbody.append(row);
  }
  $('footer-info').textContent='每 '+snapshot.interval_seconds+' 秒检测 · 保留最近 '+snapshot.retention+' 条 · 时刻为本地时间';
}
function svgElement(tag,attributes) { const el=document.createElementNS('http://www.w3.org/2000/svg',tag); for(const [k,v] of Object.entries(attributes))el.setAttribute(k,v);return el; }
async function detail(entry) {
  const selectedKey=key(entry);
  const records=await api('/api/v1/results?limit=40&node='+encodeURIComponent(entry.node)+'&check_id='+encodeURIComponent(entry.check.id));
  if(chosen!==selectedKey)return;
  const history=records.filter(r=>r.target===entry.check.target && r.kind===entry.check.kind).sort((a,b)=>new Date(a.started_at)-new Date(b.started_at));
  $('detail-title').textContent=entry.check.name+' · 响应趋势'; $('detail-subtitle').textContent=entry.node+' / '+entry.check.kind.toUpperCase()+' · 最近 '+history.length+' 次';
  const chart=$('chart'); chart.replaceChildren();
  if(!history.length)chart.append(text('p','等待该节点的第一条检测结果','empty'));
  else {
    const width=700,height=170,left=42,right=16,top=12,bottom=28,max=Math.max(1,...history.map(r=>r.duration_ms))*1.15;
    const svg=svgElement('svg',{viewBox:`0 0 ${width} ${height}`,role:'img','aria-label':'最近检测耗时折线图，红点表示失败'});
    for(let i=0;i<4;i++){const y=top+(height-top-bottom)*i/3;svg.append(svgElement('line',{x1:left,x2:width-right,y1:y,y2:y,stroke:'#edf1f5','stroke-dasharray':'3 5'}));const t=svgElement('text',{x:left-8,y:y+4,'text-anchor':'end'});t.textContent=(max*(1-i/3)).toFixed(max < 10 ? 2 : 0);svg.append(t);}
    const points=history.map((r,i)=>[history.length===1?(width+left-right)/2:left+i*(width-left-right)/(history.length-1),height-bottom-r.duration_ms/max*(height-top-bottom)]);
    svg.append(svgElement('polyline',{points:points.map(p=>p.join(',')).join(' '),fill:'none',stroke:'#13a77a','stroke-width':2,'stroke-linejoin':'round'}));
    points.forEach((p,i)=>{const circle=svgElement('circle',{cx:p[0],cy:p[1],r:history.length<10?4:2.5,fill:history[i].success?'#13a77a':'#dd6262',stroke:'white','stroke-width':1.5});const title=svgElement('title',{});title.textContent=clock(history[i].started_at)+' · '+milliseconds(history[i].duration_ms)+' ms'+(history[i].error?' · '+history[i].error:'');circle.append(title);svg.append(circle);});
    for(const i of new Set([0,history.length-1])){const t=svgElement('text',{x:points[i][0],y:height-5,'text-anchor':i===0?'start':'end'});t.textContent=clock(history[i].started_at);svg.append(t);}chart.append(svg);
  }
  const facts=$('facts');facts.replaceChildren();
  if(entry.latest){const r=entry.latest,items=[['检测结果',r.error||'通过'],['样本数',entry.samples]];
    if(r.status_code)items.push(['HTTP',r.status_code]);if(r.answers)items.push(['解析',r.answers.join(', ')]);if(r.remote_addr)items.push(['地址',r.remote_addr]);
    if(r.certificate)items.push(['证书剩余',r.certificate.days_left+' 天'],['到期',new Date(r.certificate.expires_at).toLocaleDateString()]);
    if(r.kind==='http')items.push(['DNS',milliseconds(r.timings.dns_ms||0)+' ms'],['连接',milliseconds(r.timings.connect_ms||0)+' ms'],['TLS',milliseconds(r.timings.tls_ms||0)+' ms'],['首字节',milliseconds(r.timings.ttfb_ms||0)+' ms']);
    for(const [label,value]of items){const item=text('span',label,'fact');item.append(text('b',String(value)));facts.append(item);}}
}
function showError(error){$('notice').hidden=false;$('notice').textContent=error.message||'连接失败，请稍后重试。';$('connection').className='pill stale';$('connection').textContent='连接中断';}
async function refresh(){if(busy)return;busy=true;try{
  snapshot=await api('/api/v1/state');$('login').hidden=true;$('notice').hidden=true;$('connection').className='pill ok';$('connection').textContent='看板已连接';
  if(!chosen && snapshot.entries.length)chosen=key(snapshot.entries[0]);render();
  const entry=snapshot.entries.find(e=>key(e)===chosen);if(entry)await detail(entry);
  const recent=await api('/api/v1/results?limit=8');const list=$('activity-list');list.replaceChildren();
  if(!recent.length)list.append(text('li','等待第一轮检测完成。'));
  for(const r of recent){const li=document.createElement('li');li.append(text('span','','dot'+(r.success?'':' red')));const content=text('div',r.check_id+(r.success?' · 检测通过':' · 检测异常'));content.append(text('small',r.node+' · '+(r.error||milliseconds(r.duration_ms)+' ms')));li.append(content,text('time',clock(r.started_at)));list.append(li);}
}catch(error){showError(error);}finally{busy=false;}}
$('login-form').addEventListener('submit',event=>{event.preventDefault();token=$('token').value.trim();$('token').value='';refresh();});
$('refresh').addEventListener('click',refresh);$('node-filter').addEventListener('change',()=>{if(snapshot)render();});$('type-filter').addEventListener('change',()=>{if(snapshot)render();});
refresh();setInterval(refresh,5000);
