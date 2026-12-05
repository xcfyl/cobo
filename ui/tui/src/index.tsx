import React, {useEffect, useMemo, useState} from 'react';
import {Box, Text, render, useApp, useInput, useStdout, type Key} from 'ink';
import {randomUUID} from 'node:crypto';
import wrapAnsi from 'wrap-ansi';
import {api, clean, stream, type MCP, type Profile, type Profiles, type Probe, type Session, type Snapshot, type ToolLog, type ToolOutput} from './api.js';
import {Composer, Form, commandMenuLimit, type Draft, type Field} from './forms.js';
import {blankProvider, providerPresets} from './providerPresets.js';
import {matchCommands} from './commands.js';
import {anchorAt, buildTranscript, renderLiveReply, renderTranscript, transcriptTop, type TranscriptAnchor, type ToolBlock} from './transcript.js';
import {applyOpenLog, applySessionEvent, hydrateOpenLog, type OpenLog} from './sessionEvents.js';

type Screen = 'home' | 'create' | 'task' | 'providers' | 'presets' | 'profile' | 'choose' | 'mcp' | 'diff';
type ModelScreen = 'providers' | 'choose';
type ProfileMode = 'edit' | 'preset' | 'custom';
const states: Record<string,string> = {
  queued:'排队', running:'运行中', completed:'已完成', failed:'失败',
  cancelled:'已取消', interrupted:'已中断', unknown:'结果未知',
};
const providerFields: Field[] = [
  {name:'name',label:'名称'}, {name:'protocol',label:'协议'},
  {name:'url',label:'Base URL'}, {name:'key',label:'API Key',secret:true},
  {name:'model',label:'模型 ID'}, {name:'context',label:'上下文窗口'},
  {name:'output',label:'最大输出'},
];
type Values = Record<string,string>;

function App() {
  const {exit} = useApp();
  const {stdout} = useStdout();
  const [screen, setScreen] = useState<Screen>('task');
  const [sessions, setSessions] = useState<Session[]>([]);
  const [providers, setProviders] = useState<Profiles>();
  const [sessionId, setSessionId] = useState('');
  const [snapshot, setSnapshot] = useState<Snapshot>();
  const [draftProfileId, setDraftProfileId] = useState('');
  const [unsent, setUnsent] = useState('');
  const [selected, setSelected] = useState(0);
  const [profile, setProfile] = useState<Profile>(blankProvider);
  const [profileMode, setProfileMode] = useState<ProfileMode>('edit');
  const [profileReturn, setProfileReturn] = useState<ModelScreen | 'task'>('providers');
  const [mcp, setMcp] = useState<MCP>({name:'',command:'',args:[]});
  const [mcpReturn, setMcpReturn] = useState<'home' | 'task'>('home');
  const [detail, setDetail] = useState('');
  const [notice, setNotice] = useState('');
  const [connection, setConnection] = useState('');
  const [offset, setOffset] = useState(0);
  const [size, setSize] = useState({rows:stdout.rows||28,columns:stdout.columns||80});
  const rows = Math.max(4, size.rows-11);
  const width = Math.max(8,size.columns-2);
  const [draft, setDraft] = useState<Draft>({text:'',position:0});
  const [dismissedMenu, setDismissedMenu] = useState<string>();
  const [anchor, setAnchor] = useState<TranscriptAnchor>();
  const [toolFocus, setToolFocus] = useState<string>();
  const [expandedTools, setExpandedTools] = useState<ReadonlySet<string>>(()=>new Set());
  const [openLogs, setOpenLogs] = useState<ReadonlyMap<string,OpenLog>>(()=>new Map());
  const [models, setModels] = useState<string[]>([]);
  const [nextModel, setNextModel] = useState(0);

  function go(target: Screen) {
    setSelected(0); setOffset(0); setNotice(''); setScreen(target);
  }
  function fail(error: unknown) {
    setNotice(clean(error instanceof Error ? error.message : String(error)));
  }
  async function openHome() {
    go('home');
    try {setSessions(await api<Session[]>('/sessions'));} catch(e) {fail(e);}
  }
  async function refreshProviders() {
    const list = await api<Profiles>('/providers');
    setProviders(list);
    return list;
  }
  async function openProviders(target: ModelScreen = 'providers') {
    try {
      await refreshProviders();
      go(target);
      return true;
    } catch(e) {
      fail(e);
      return false;
    }
  }
  function openSession(id: string) {
    if (id !== sessionId) {
      setSnapshot(undefined);setSessionId(id);setUnsent('');
      setDraft({text:'',position:0});setDismissedMenu(undefined);
      setAnchor(undefined);setToolFocus(undefined);setExpandedTools(new Set());
      setOpenLogs(new Map());
    }
    go('task');
  }
  useEffect(() => {
    function resize() {
      setSize({rows:stdout.rows||28,columns:stdout.columns||80});
    }
    stdout.on('resize',resize);
    return () => {stdout.off('resize',resize);};
  }, [stdout]);
  useEffect(() => {
    const stop = new AbortController();
    void api<Profiles>('/providers','GET',undefined,stop.signal)
      .then(list => { if (!stop.signal.aborted) setProviders(current => current ?? list); })
      .catch(() => {});
    return () => stop.abort();
  }, []);
  useEffect(() => {
    if (!sessionId) return;
    const stop = new AbortController();
    const id = sessionId;
    let retry: ReturnType<typeof setTimeout> | undefined;
    async function connect() {
      try {
        const initial = await api<Snapshot>('/sessions/' + id, 'GET', undefined, stop.signal);
        if (stop.signal.aborted) return;
        setOpenLogs(new Map()); setSnapshot(initial); setConnection('');
        await stream(id, initial.after, stop.signal, event => {
          if (stop.signal.aborted) return;
          setSnapshot(current => current?.session.id===id ? applySessionEvent(current,event) : current);
          if (event.type==='tool.output') {
            const output=event.data as ToolOutput;
            setOpenLogs(current=>{
              const open=current.get(output.callId);
              return open ? new Map(current).set(output.callId,applyOpenLog(open,event.id,output)) : current;
            });
          }
        }, partial => {
          if (!stop.signal.aborted) setSnapshot(current => current && partial.revision >= current.partial.revision
            ? {...current, partial} : current);
        });
      } catch(e) {
        if (!stop.signal.aborted) setConnection(clean(String((e as Error).message ?? e)));
      } finally {
        if (!stop.signal.aborted) retry=setTimeout(() => void connect(),1000);
      }
    }
    void connect();
    return () => {stop.abort(); clearTimeout(retry);};
  }, [sessionId]);

  function addProvider(from: ModelScreen | 'task') {
    setProfileReturn(from);
    go('presets');
  }
  function returnToModels() {
    if (profileReturn === 'task') go('task');
    else void openProviders(profileReturn);
  }
  function editProfile(item: Profile, from: ModelScreen | 'task', mode: ProfileMode = 'edit') {
    setProfile(item); setProfileReturn(from); setProfileMode(mode);
    setModels([]); setNextModel(0); go('profile');
  }
  async function chooseModel(item: Profile) {
    if (sessionId) {
      await api('/sessions/' + sessionId + '/model','PUT',{profileId:item.id});
      setSnapshot(current => current && ({
        ...current, session: {...current.session, profileId: item.id},
      }));
    } else {
      setDraftProfileId(item.id);
    }
    go('task');
    setNotice('下次发送将使用 ' + clean(item.name) + ' / ' + clean(item.model));
  }
  async function openDiff() {
    try {setDetail((await api<{diff:string}>('/sessions/' + sessionId + '/diff')).diff); go('diff');}
    catch(e) {fail(e);}
  }
  async function openMcp(from: 'home' | 'task') {
    try {
      setMcp(await api<MCP>('/mcp'));
      setMcpReturn(from);
      go('mcp');
      return true;
    } catch(e) {fail(e);return false;}
  }
  function closeMcp() {
    if (mcpReturn === 'task') go('task'); else void openHome();
  }
  const last = snapshot?.runs.at(-1);
  const busy = last?.state === 'queued' || last?.state === 'running';
  const modelScreen = screen === 'providers' || screen === 'choose';
  const profileOptions = providers?.profiles ?? [];
  const listLength = screen === 'presets' ? providerPresets.length + 1 : modelScreen ? profileOptions.length + 1 : sessions.length;
  const isList = screen === 'home' || screen === 'presets' || modelScreen;
  const blocks = useMemo(()=>buildTranscript(snapshot?.messages ?? [], snapshot?.tools ?? []),[snapshot?.messages,snapshot?.tools]);
  const toolBlocks = useMemo(()=>blocks.filter((block):block is ToolBlock=>block.kind==='tool'),[blocks]);
  useEffect(()=>{
    if (!sessionId || snapshot?.session.id!==sessionId) return;
    for (const block of toolBlocks) {
      if (!expandedTools.has(block.id)) continue;
      for (const tool of block.calls) {
        const id=tool.call.id;
        if (tool.call.name!=='run_command' || openLogs.has(id) ||
          !(tool.record?.execution || tool.record?.preview?.length || tool.state==='running')) continue;
        const request=Symbol();
        setOpenLogs(current=>new Map(current).set(id,{state:'loading',request,pending:[]}));
        const route='/sessions/'+sessionId+'/tools/'+id+'/output';
        void api<ToolLog>(route,'GET',undefined,AbortSignal.timeout(5000)).then(log=>{
          setOpenLogs(current=>{
            const existing=current.get(id);
            const next=hydrateOpenLog(existing,request,log);
            return next && next!==existing ? new Map(current).set(id,next) : current;
          });
        }).catch(error=>{
          setOpenLogs(current=>{
            const existing=current.get(id);
            return existing?.state==='loading' && existing.request===request
              ? new Map(current).set(id,{state:'error',message:clean(String(error.message??error))}) : current;
          });
        });
      }
    }
  },[sessionId,snapshot?.session.id,toolBlocks,expandedTools,openLogs]);
  const focusedTool = toolBlocks.find(tool=>tool.id===toolFocus);
  const menu = !focusedTool && draft.text !== dismissedMenu ? matchCommands(draft.text) : [];
  const history = useMemo(()=>renderTranscript(blocks,width,expandedTools,focusedTool?.id,openLogs),[blocks,width,expandedTools,focusedTool?.id,openLogs]);
  const live = useMemo(()=>snapshot?.partial.text
    ? renderLiveReply(snapshot.partial.runId ?? '',snapshot.partial.text,width) : [],[snapshot?.partial,width]);
  const transcript = useMemo(()=>[...history,...live],[history,live]);
  const setupRequired = !!providers && profileOptions.length === 0;
  const transcriptHeight = Math.max(0,size.rows-6-Math.min(menu.length,commandMenuLimit)
    -(setupRequired?2:0)-(last?1:0)-(connection?1:0)-(notice?1:0)-(unsent?1:0));
  const top = transcriptTop(transcript,transcriptHeight,anchor);

  function moveViewport(delta: number) {
    const tail = Math.max(0,transcript.length-transcriptHeight);
    const next = Math.max(0,Math.min(tail,top+delta));
    setAnchor(next===tail ? undefined : anchorAt(transcript,next));
  }
  function focusTool(tool: ToolBlock) {
    const line = transcript.findIndex(row=>row.block===tool.id);
    if (line>=0) setAnchor(anchorAt(transcript,Math.max(0,line-2)));
    setToolFocus(tool.id);
  }
  function openTools() {
    const lastTool = toolBlocks.at(-1);
    if (lastTool) {
      focusTool(lastTool);
      setNotice('');
    } else {
      setNotice('当前会话还没有工具记录。');
    }
  }
  useInput((input, key) => {
    if (isList) {
      if (key.upArrow) {setSelected(v => Math.max(0,v-1)); return;}
      if (key.downArrow) {setSelected(v => Math.min(Math.max(0,listLength-1),v+1)); return;}
    }
    if (screen === 'home') {
      if (input === 'q') {exit(); return;}
      if (key.escape) {go('task'); return;}
      if (input === 'n') {go('create'); return;}
      if (input === 'p') {void openProviders(); return;}
      if (input === 'r') {void openHome(); return;}
      if (input === 'm') {void openMcp('home'); return;}
      if (key.return && sessions[selected]) openSession(sessions[selected].id);
      return;
    }
    if (screen === 'presets') {
      if (key.escape) returnToModels();
      if (key.return) {
        const preset = providerPresets[selected];
        if (!preset) {
          editProfile(blankProvider,profileReturn,'custom');
          return;
        }
        const existing = profileOptions.find(p =>
          p.name === preset.name && p.url === preset.url && p.protocol === preset.protocol);
        editProfile(existing ?? preset,profileReturn,'preset');
      }
      return;
    }
    if (screen === 'providers' || screen === 'choose') {
      if (key.escape) {if (screen === 'choose') go('task'); else void openHome(); return;}
      const p = profileOptions[selected];
      if (input === 'n' || (key.return && selected === profileOptions.length)) {
        addProvider(screen);
        return;
      }
      if (!p) return;
      if (screen === 'choose' && key.return) {
        void chooseModel(p).catch(fail);
      } else if (key.return || input === 'e') {
        editProfile(p,screen);
      } else if (input === 'd') {
        void api('/providers/default','PUT',{profileId:p.id}).then(() => openProviders(screen)).catch(fail);
      }
      return;
    }
    if (screen === 'diff'){
      if (key.escape) go('task');
      else if (key.pageUp || key.upArrow) setOffset(v=>Math.max(0,v-rows));
      else if (key.pageDown || key.downArrow) setOffset(v=>v+rows);
    }
  }, {isActive:isList || screen === 'diff'});

  async function sendTask(input: string) {
    const command = input.trim();
    if (command === '/model') return openProviders('choose');
    if (command === '/logs') {openTools();return true;}
    if (command === '/sessions') {await openHome();return true;}
    if (command === '/mcp') return openMcp('task');
    if (command === '/diff') {
      if (sessionId) await openDiff();
      else setNotice('开始会话后可以查看 Git diff。');
      return true;
    }
    try {
      if (command === '/setup') {
        await refreshProviders();
        addProvider('task');
        return true;
      }
      if (matchCommands(command).length>0) {
        setNotice('命令还没输完。可用 Tab 补全。');
        return false;
      }
      let id = sessionId;
      let profileId = draftProfileId;
      if (id) {
        const current = snapshot?.session.id === id ? snapshot : await api<Snapshot>('/sessions/' + id);
        profileId = current.session.profileId;
      }
      if (!profileId) {
        const list = await refreshProviders();
        profileId = list.defaultId;
        if (!profileId) {
          setUnsent(input);
          setNotice(list.profiles.length === 0
            ? '消息未发送。请先用 /setup 添加模型提供商。'
            : '消息未发送。请用 /model 为会话选择模型。');
          return true;
        }
      }
      if (!id) {
        const created = await api<Session>('/sessions','POST',{workspace:process.cwd(), profileId});
        id = created.id;
        setSessionId(id);
      }
      await api('/sessions/' + id + '/runs','POST',{input, submissionId:randomUUID()});
      setAnchor(undefined);setNotice('');setUnsent('');
      return true;
    } catch(e) {fail(e);return false;}
  }
  function taskKeys(input: string,key: Key) {
    if (focusedTool && (key.escape || (key.ctrl && input === 'l'))) {setToolFocus(undefined);return true;}
    if (key.escape) {void openHome();return true;}
    if (key.pageUp) {moveViewport(-Math.max(1,transcriptHeight-2));return true;}
    if (key.pageDown) {moveViewport(Math.max(1,transcriptHeight-2));return true;}
    if (key.end && (anchor || !draft.text || focusedTool)) {setAnchor(undefined);return true;}
    if (key.ctrl && input === 'd') {if (sessionId) void openDiff();return true;}
    if (key.ctrl && input === 'l') {openTools();return true;}
    if (key.ctrl && input === 'o') {void openProviders('choose');return true;}
    if (key.ctrl && input === 'x' && last && busy) {
      void api('/runs/' + last.id + '/cancel','POST').catch(fail);return true;
    }
    if (!focusedTool) return false;
    if (key.upArrow || key.downArrow) {
      const index = toolBlocks.findIndex(tool=>tool.id===focusedTool.id);
      const next = toolBlocks[index + (key.upArrow ? -1 : 1)];
      if (next) focusTool(next);
    } else if (key.return) {
      focusTool(focusedTool);
      if (expandedTools.has(focusedTool.id)) {
        setOpenLogs(current=>{
          const next=new Map(current);
          for (const tool of focusedTool.calls) next.delete(tool.call.id);
          return next;
        });
      }
      setExpandedTools(current=>{
        const next = new Set(current);
        if (next.has(focusedTool.id)) next.delete(focusedTool.id);
        else next.add(focusedTool.id);
        return next;
      });
    }
    return true;
  }
  const banner = <Box justifyContent="space-between"><Text bold color="cyan">Cobo</Text><Text dimColor>本机编码工作台</Text></Box>;
  const warning = notice ? <Text color="yellow">{notice}</Text> : null;
  if (screen === 'home') {
    const first = Math.max(0,selected-rows+1);
    return <Box flexDirection="column" paddingX={1}>{banner}
      <Text bold>会话</Text>
      {sessions.length === 0 && <Text dimColor>还没有会话。按 Esc 返回聊天，或按 n 选择其他工作区。</Text>}
      {sessions.slice(first,first+rows).map((s,i) => <Text key={s.id} color={i+first===selected?'cyan':undefined}>{i+first===selected?'›':' '} {clean(s.title)}  <Text dimColor>{clean(s.workspace)}</Text></Text>)}
      {warning}<Text dimColor>↑↓ 选择 · Enter 打开 · n 新建 · p 模型 · m MCP · r 刷新 · Esc 聊天 · q 退出</Text>
    </Box>;
  }
  if (screen === 'create') return <Form title="新建会话" fields={[{name:'workspace',label:'工作区路径'},{name:'title',label:'标题（可选）'}]}
    initial={{workspace:process.cwd()}} close={() => void openHome()}
    save={async values=>{const s=await api<Session>('/sessions','POST',values);openSession(s.id);}}/>;
  if (screen === 'providers' || screen === 'choose') {
    const first=Math.max(0,selected-rows+1);
    const adding=selected===profileOptions.length;
    return <Box flexDirection="column" paddingX={1}>{banner}
      <Text bold>{screen === 'choose' ? '/model · 选择模型或添加提供商' : '模型提供商'}</Text>
      {profileOptions.slice(first,first+rows).map((p,i)=><Text key={p.id} color={first+i===selected?'cyan':undefined}>
        {first+i===selected?'›':' '} {clean(p.name)} / {clean(p.model)} {p.id===providers?.defaultId?' · 默认':''}
      </Text>)}
      {profileOptions.length<first+rows&&<Text color={adding?'cyan':undefined}>{adding?'›':' '} 添加提供商</Text>}
      {warning}<Text dimColor>{screen === 'choose'?'↑↓ 移动 · Enter 确认 · n 添加 · e 编辑 · d 设默认 · Esc 返回':'↑↓ 移动 · Enter 编辑或添加 · n 添加 · d 设默认 · Esc 返回'}</Text>
    </Box>;
  }
  if (screen === 'presets') {
    return <Box flexDirection="column" paddingX={1}>{banner}
      <Text bold>选择提供商</Text>
      {providerPresets.map((item,i)=><Text key={item.name} color={selected===i?'cyan':undefined}>
        {selected===i?'›':' '} {item.name} <Text dimColor>· {item.model}</Text>
      </Text>)}
      <Text color={selected===providerPresets.length?'cyan':undefined}>{selected===providerPresets.length?'›':' '} 自定义提供商</Text>
      <Text dimColor>↑↓ 选择 · Enter 继续 · Esc 返回</Text>
    </Box>;
  }
  if (screen === 'profile') {
    const keyOnly = profileMode === 'preset';
    const initial:Values={name:profile.name,protocol:profile.protocol,url:profile.url,model:profile.model,
      key:'',context:String(profile.context),output:String(profile.output)};
    function payload(v:Values) {
      const {key,...rest}=v;
      if (keyOnly) {
        const secret=key.trim();
        if (!secret || secret==='-') throw new Error('请输入 API Key。');
        return {profile, key:secret, clearKey:false};
      }
      return {profile:{...profile,...rest,context:Number(v.context),output:Number(v.output)}, key:key==='-'?'':key.trim(), clearKey:key==='-'};
    }
    return <Box flexDirection="column">
      {keyOnly && <Text dimColor>{profile.model} · {profile.url}</Text>}
      <Form title={keyOnly?profile.name:profile.id?'编辑提供商':'新增提供商'}
        fields={keyOnly?providerFields.filter(field=>field.name==='key'):providerFields} initial={initial}
        hint={keyOnly?'Enter 保存 · Ctrl+T 测试 · Esc 返回':'协议填 chat-completions 或 anthropic · Key 留空可沿用或免认证，填 - 清除 · Ctrl+L 查模型 · Ctrl+N 选模型 · Ctrl+T 测试 · Ctrl+S 保存'}
        close={() => {if (profileMode === 'edit') returnToModels(); else go('presets');}}
        save={async v=>{
          const saved=await api<Profile>('/providers','PUT',payload(v));
          if (!providers?.defaultId) await api('/providers/default','PUT',{profileId:saved.id});
          if (profileReturn === 'task' || (profileReturn === 'choose' && profileMode !== 'edit')) {
            await refreshProviders();
            await chooseModel(saved);
          } else await openProviders(profileReturn);
        }}
        extra={(key,v)=>{
          if (key==='t') return Promise.resolve().then(()=>api<Probe>('/providers/test','POST',payload(v))).then(result=>{
              setNotice('文本 '+(result.text?'通过':'未通过')+' · 流式 '+(result.streaming?'通过':'未验证')+
                ' · 工具 '+(result.tools?'通过':'未验证')+(result.detail?' · '+clean(result.detail):''));
            });
          if (keyOnly) return;
          if (key==='l') return api<string[]>('/providers/models','POST',payload(v)).then(list=>{
            setModels(list);setNextModel(0);
            setNotice(list.length===0?'未返回模型，可手动输入 ID。':'已读取 '+list.length+' 个模型。按 Ctrl+N 选择。');
          });
          if (key==='n' && models.length) {
            const name=models[nextModel % models.length];setNextModel(nextModel+1);
            setNotice('选择 '+clean(name));return Promise.resolve({...v,model:name});
          }
        }}/>
      {warning}
    </Box>;
  }
  if (screen === 'mcp') return <Form title="MCP · 本地 stdio 服务"
    fields={[{name:'name',label:'名称'},{name:'command',label:'可执行文件（留空禁用）'},{name:'args',label:'参数 JSON 数组'}]}
    initial={{name:mcp.name,command:mcp.command,args:JSON.stringify(mcp.args??[])}}
    close={closeMcp} save={async v=>{
      const args: unknown=JSON.parse(v.args||'[]');
      if (!Array.isArray(args)||!args.every(x=>typeof x==='string')) throw new Error('参数必须是字符串的 JSON 数组。');
      await api('/mcp','PUT',{...v,args});closeMcp();
    }}/>;
  if (screen === 'diff') {
    const lines=wrapAnsi(clean(detail.trim()||'没有 Git 差异。'),width,{hard:true,trim:false}).split('\n');
    const first=Math.min(Math.max(0,lines.length-rows),offset);
    return <Box flexDirection="column" paddingX={1}>{banner}<Text bold>Git diff</Text>
      {lines.slice(first,first+rows).map((line,i)=><Text wrap="truncate-end" key={i} color={line.startsWith('+')?'green':line.startsWith('-')?'red':undefined}>{line||' '}</Text>)}
      <Text dimColor>↑↓ / PgUp PgDn 翻页 · Esc 返回</Text></Box>;
  }

  return <Box flexDirection="column" height={size.rows} paddingX={1}>
    <Text bold color="cyan" wrap="truncate-end">Cobo <Text color="white">· {clean(snapshot?.session.title??(sessionId?'正在打开会话…':'新对话'))}</Text></Text>
    <Text dimColor wrap="truncate-end">{clean(snapshot?.session.workspace??process.cwd())}</Text>
    {setupRequired && <Box flexDirection="column">
      <Text bold color="yellow">Setup Required</Text>
      <Text wrap="truncate-end">输入 <Text color="cyan">/setup</Text> 添加第一个模型提供商。</Text>
    </Box>}
    {last&&<Text wrap="truncate-end" color={busy?'yellow':last.error?'red':'green'}>{states[last.state]??last.state} · {clean(last.provider)} / {clean(last.model)}{last.error?' · '+clean(last.error):''}</Text>}
    {connection&&<Text wrap="truncate-end" color="yellow">尝试重连 · {connection}</Text>}
    <Box flexDirection="column" height={transcriptHeight} overflow="hidden">
      {transcript.slice(top,top+transcriptHeight).map(row=><Text key={row.block+':'+row.line} wrap="truncate-end">{row.text||' '}</Text>)}
    </Box>
    {notice&&<Text color="yellow" wrap="truncate-end">{notice}</Text>}
    {unsent&&<Text dimColor wrap="truncate-end">↑ 取回未发送的消息</Text>}
    <Composer submit={sendTask} shortcuts={taskKeys} unsent={unsent} draft={draft}
      change={value=>{setDraft(value);if (value.text!==draft.text) setDismissedMenu(undefined);}}
      menu={menu} dismiss={()=>setDismissedMenu(draft.text)} width={width} focused={!focusedTool}/>
    <Text dimColor wrap="truncate-end">{menu.length>0?'↑↓ 选择 · Tab 补全 · Enter 执行 · Esc 收起':
      focusedTool?'↑↓ 选择工具 · Enter 展开/收起 · Esc 回到输入 · PgUp/PgDn 翻页':
      'Enter 发送 · / 命令 · Esc 会话'+(anchor?' · End 追随最新':'')+(sessionId?' · Ctrl+L 工具 · Ctrl+X 取消':'')}</Text>
  </Box>;
}

if (!process.stdin.isTTY || !process.stdout.isTTY) {
  console.error('Cobo TUI 需要交互式终端。');
  process.exitCode = 1;
} else {
  await render(<App/>).waitUntilExit();
}
