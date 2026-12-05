import React, {useEffect, useMemo, useState} from 'react';
import {Box, Text, render, useApp, useStdout, type Key} from 'ink';
import {randomUUID} from 'node:crypto';
import stringWidth from 'string-width';
import wrapAnsi from 'wrap-ansi';
import {ApiError, api, clean, stream, type Approval, type ApprovalScope, type Compaction, type ExtensionCommand, type ExtensionInfo, type MCP, type MCPServerStatus, type Profile, type Profiles, type Probe, type Run, type Session, type SessionMode, type Snapshot, type ToolLog, type ToolOutput, type ToolPolicy, type UndoResult} from './api.js';
import {activeAtQuery, applyAtCompletion, extractImageAttachments, fuzzyMatchFiles} from './atFiles.js';
import {expandExtensionCommand, matchCommands} from './commands.js';
import {styleDiffLine} from './diff.js';
import {Composer, Form, commandMenuLimit, composerBoxRows, type Draft, type Field} from './forms.js';
import {enableMouseTracking, useMouse, useSafeInput} from './mouse.js';
import {blankProvider, providerPresets} from './providerPresets.js';
import {activeRun, activeSubagent, applyOpenLog, applySessionEvent, executionModes, formatApprovalPreview, formatUndoSummary, formatUsageBadge, hydrateOpenLog, modeLabel, nextMode, pendingApproval, type OpenLog} from './sessionEvents.js';
import {palette, spinnerFrame} from './theme.js';
import {anchorAt, blockAtViewportRow, buildTranscript, renderLiveReply, renderTranscript, transcriptTop, type ReasoningBlock, type ToolBlock, type ToolCall, type TranscriptAnchor} from './transcript.js';
import {Welcome, welcomeRows} from './welcome.js';
import {shortenPath} from './welcomeInfo.js';

type Screen = 'home' | 'create' | 'rename' | 'task' | 'providers' | 'presets' | 'profile' | 'choose' | 'mcp' | 'mcpList' | 'extensions' | 'policy' | 'mode' | 'diff';
type ModelScreen = 'providers' | 'choose';
type ProfileMode = 'edit' | 'preset' | 'custom';
const states: Record<string, string> = {
  queued: '排队', running: '运行中', waiting: '待批准', completed: '已完成', failed: '失败',
  cancelled: '已取消', interrupted: '已中断', unknown: '结果未知',
};
const phases: Record<string, string> = {
  requesting: '请求模型中', streaming: '生成回复中', retrying: '重试中', compacting: '压缩上下文中',
};
const providerFields: Field[] = [
  {name: 'name', label: '名称'}, {name: 'protocol', label: '协议'},
  {name: 'url', label: 'Base URL'}, {name: 'key', label: 'API Key', secret: true},
  {name: 'model', label: '模型 ID'}, {name: 'context', label: '上下文窗口'},
  {name: 'output', label: '最大输出'},
];
type Values = Record<string, string>;

function elapsed(run: Run): string {
  if (!run.started) return '';
  const stamp = (value: string) => Date.parse(value.includes('T') ? value : value.replace(' ', 'T') + 'Z');
  const start = stamp(run.started);
  const end = run.finished ? stamp(run.finished) : Date.now();
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return '';
  const ms = end - start;
  if (ms < 1000) return ms + 'ms';
  if (ms < 60000) return (ms / 1000).toFixed(1) + 's';
  return Math.floor(ms / 60000) + 'm ' + Math.round((ms % 60000) / 1000) + 's';
}

function HintBar({items}: {items: Array<[string, string]>}) {
  return <Box height={1}>
    <Text wrap="truncate-end">
      {items.map(([key, desc], i) => <React.Fragment key={key + desc}>
        {i > 0 && <Text color={palette.divider}> · </Text>}
        <Text color={palette.secondary} bold>{key}</Text>
        <Text color={palette.muted}> {desc}</Text>
      </React.Fragment>)}
    </Text>
  </Box>;
}

function App() {
  const {exit} = useApp();
  const {stdout} = useStdout();
  const [screen, setScreen] = useState<Screen>('task');
  const [sessions, setSessions] = useState<Session[]>([]);
  const [providers, setProviders] = useState<Profiles>();
  const [providersReady, setProvidersReady] = useState(false);
  const [sessionId, setSessionId] = useState('');
  const [snapshot, setSnapshot] = useState<Snapshot>();
  const [draftProfileId, setDraftProfileId] = useState('');
  const [draftMode, setDraftMode] = useState<SessionMode>('workspace-write');
  const [unsent, setUnsent] = useState('');
  const [selected, setSelected] = useState(0);
  const [profile, setProfile] = useState<Profile>(blankProvider);
  const [profileMode, setProfileMode] = useState<ProfileMode>('edit');
  const [profileReturn, setProfileReturn] = useState<ModelScreen | 'task'>('providers');
  const [mcp, setMcp] = useState<MCP>({name: '', command: '', args: []});
  const [mcpStatuses, setMcpStatuses] = useState<MCPServerStatus[]>([]);
  const [mcpReturn, setMcpReturn] = useState<'home' | 'task'>('home');
  const [extensions, setExtensions] = useState<ExtensionInfo[]>([]);
  const [policy, setPolicy] = useState<ToolPolicy>({});
  const [detail, setDetail] = useState('');
  const [notice, setNotice] = useState('');
  const [connection, setConnection] = useState('');
  const [offset, setOffset] = useState(0);
  const [size, setSize] = useState({rows: stdout.rows || 28, columns: stdout.columns || 80});
  const rows = Math.max(4, size.rows - 6);
  const width = Math.max(8, size.columns - 2);
  const [draft, setDraft] = useState<Draft>({text: '', position: 0});
  const [dismissedMenu, setDismissedMenu] = useState<string>();
  const [dismissedFileToken, setDismissedFileToken] = useState<string>();
  const [workspaceFiles, setWorkspaceFiles] = useState<string[]>([]);
  const [fileMenuIndex, setFileMenuIndex] = useState(0);
  const [pendingImages, setPendingImages] = useState<string[]>([]);
  const [sessionQuery, setSessionQuery] = useState('');
  const [sessionSearching, setSessionSearching] = useState(false);
  const [showArchived, setShowArchived] = useState(false);
  const [renamingSession, setRenamingSession] = useState<Session>();
  const [anchor, setAnchor] = useState<TranscriptAnchor>();
  const [focus, setFocus] = useState<string>();
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const [openLogs, setOpenLogs] = useState<ReadonlyMap<string, OpenLog>>(() => new Map());
  const [models, setModels] = useState<string[]>([]);
  const [nextModel, setNextModel] = useState(0);
  const [menuIndex, setMenuIndex] = useState(0);
  const [tick, setTick] = useState(0);

  useEffect(() => enableMouseTracking(stdout), [stdout]);

  function go(target: Screen) {
    setSelected(0); setOffset(0); setNotice(''); setScreen(target);
  }
  function fail(error: unknown) {
    setNotice(clean(error instanceof Error ? error.message : String(error)));
  }
  async function loadSessions(query = sessionQuery, archived = showArchived) {
    const params = new URLSearchParams();
    if (query.trim()) params.set('q', query.trim());
    params.set('archived', archived ? 'true' : 'false');
    try {
      const list = await api<Session[]>('/sessions?' + params.toString());
      setSessions(list);
      setSelected(prev => Math.min(prev, Math.max(0, list.length - 1)));
    } catch (e) {fail(e);}
  }
  async function openHome(query = sessionQuery, archived = showArchived) {
    setSessionSearching(false);
    go('home');
    await loadSessions(query, archived);
  }
  async function refreshProviders() {
    const list = await api<Profiles>('/providers');
    setProviders(list);
    setProvidersReady(true);
    return list;
  }
  async function openProviders(target: ModelScreen = 'providers') {
    try {
      await refreshProviders();
      go(target);
      return true;
    } catch (e) {
      fail(e);
      return false;
    }
  }
  function openSession(id: string) {
    if (id !== sessionId) {
      setSnapshot(undefined); setSessionId(id); setUnsent('');
      setDraft({text: '', position: 0}); setDismissedMenu(undefined);
      setDismissedFileToken(undefined); setPendingImages([]);
      setAnchor(undefined); setFocus(undefined); setExpanded(new Set());
      setOpenLogs(new Map());
    }
    go('task');
  }
  useEffect(() => {
    function resize() {
      setSize({rows: stdout.rows || 28, columns: stdout.columns || 80});
    }
    stdout.on('resize', resize);
    return () => {stdout.off('resize', resize);};
  }, [stdout]);
  useEffect(() => {
    const stop = new AbortController();
    void api<Profiles>('/providers', 'GET', undefined, stop.signal)
      .then(list => { if (!stop.signal.aborted) setProviders(current => current ?? list); })
      .catch(() => {})
      .finally(() => { if (!stop.signal.aborted) setProvidersReady(true); });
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
          setSnapshot(current => current?.session.id === id ? applySessionEvent(current, event) : current);
          if (event.type === 'tool.output') {
            const output = event.data as ToolOutput;
            setOpenLogs(current => {
              const open = current.get(output.callId);
              return open ? new Map(current).set(output.callId, applyOpenLog(open, event.id, output)) : current;
            });
          }
        }, partial => {
          if (!stop.signal.aborted) setSnapshot(current => current && partial.revision >= current.partial.revision
            ? {...current, partial} : current);
        });
      } catch (e) {
        if (!stop.signal.aborted) setConnection(clean(String((e as Error).message ?? e)));
      } finally {
        if (!stop.signal.aborted) retry = setTimeout(() => void connect(), 1000);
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
      await api('/sessions/' + sessionId + '/model', 'PUT', {profileId: item.id});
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
    try {setDetail((await api<{diff: string}>('/sessions/' + sessionId + '/diff')).diff); go('diff');}
    catch (e) {fail(e);}
  }
  async function loadMcpHealth() {
    const query = sessionId ? '?session=' + encodeURIComponent(sessionId) : '?workspace=' + encodeURIComponent(process.cwd());
    const list = await api<MCPServerStatus[]>('/mcp/health' + query);
    setMcpStatuses(list);
    return list;
  }
  async function openMcp(from: 'home' | 'task') {
    try {
      setMcpReturn(from);
      const list = await loadMcpHealth();
      if (list.length > 0) {
        go('mcpList');
        return true;
      }
      setMcp(await api<MCP>('/mcp'));
      go('mcp');
      return true;
    } catch (e) {fail(e); return false;}
  }
  async function openExtensions() {
    try {
      const query = sessionId ? '?session=' + encodeURIComponent(sessionId) : '?workspace=' + encodeURIComponent(process.cwd());
      setExtensions(await api<ExtensionInfo[]>('/extensions' + query));
      go('extensions');
      return true;
    } catch (e) {fail(e); return false;}
  }
  function closeMcp() {
    if (mcpReturn === 'task') go('task'); else void openHome();
  }
  async function openPolicy() {
    try {
      setPolicy(await api<ToolPolicy>('/tools/policy'));
      go('policy');
      return true;
    } catch (e) {fail(e); return false;}
  }
  async function applyMode(mode: SessionMode) {
    try {
      if (sessionId) {
        await api('/sessions/' + sessionId + '/mode', 'PUT', {mode});
        setSnapshot(current => current && ({
          ...current, session: {...current.session, mode},
        }));
      } else {
        setDraftMode(mode);
      }
      go('task');
      setNotice('执行模式已切换为 ' + modeLabel(mode) + '（' + mode + '）');
      return true;
    } catch (e) {fail(e); return false;}
  }

  const last = snapshot?.runs.at(-1);
  const spent = last ? elapsed(last) : '';
  const busy = last?.state === 'queued' || last?.state === 'running' || last?.state === 'waiting';
  const modelScreen = screen === 'providers' || screen === 'choose';
  const profileOptions = providers?.profiles ?? [];
  const listLength = screen === 'presets' ? providerPresets.length + 1
    : screen === 'mode' ? executionModes.length
    : screen === 'mcpList' ? mcpStatuses.length
    : screen === 'extensions' ? extensions.length
    : modelScreen ? profileOptions.length + 1 : sessions.length;
  const isList = screen === 'home' || screen === 'presets' || screen === 'mode' || screen === 'mcpList' || screen === 'extensions' || modelScreen;
  const blocks = useMemo(() => buildTranscript(
    snapshot?.messages ?? [], snapshot?.tools ?? [], snapshot?.compactions ?? [], snapshot?.runs ?? [], snapshot?.undone ?? [],
  ), [snapshot?.messages, snapshot?.tools, snapshot?.compactions, snapshot?.runs, snapshot?.undone]);
  const toolBlocks = useMemo(() => blocks.filter((block): block is ToolBlock => block.kind === 'tool'), [blocks]);
  const details = useMemo(() => {
    const targets = new Map<string, {entry: ReasoningBlock | ToolBlock | ToolCall; parent?: ToolBlock}>();
    for (const block of blocks) {
      if (block.kind === 'reasoning' || block.kind === 'tool') targets.set(block.id, {entry: block});
      if (block.kind === 'tool') {
        for (const entry of block.entries) targets.set(entry.id, {entry, parent: block});
      }
    }
    return targets;
  }, [blocks]);
  const hasRunningTool = useMemo(() => toolBlocks.some(block =>
    block.entries.some(entry => entry.kind === 'call' && entry.state === 'running')), [toolBlocks]);
  const animating = screen === 'task' && (busy || hasRunningTool || !!(snapshot?.partial.text || snapshot?.partial.reasoning));

  useEffect(() => {
    if (!animating) return;
    const timer = setInterval(() => setTick(t => (t + 1) % 10000), 100);
    return () => clearInterval(timer);
  }, [animating]);

  useEffect(() => {
    if (!sessionId || snapshot?.session.id !== sessionId) return;
    for (const block of toolBlocks) {
      if (!expanded.has(block.id)) continue;
      for (const tool of block.entries) {
        if (tool.kind !== 'call' || !expanded.has(tool.id)) continue;
        const id = tool.call.id;
        if (tool.call.name !== 'run_command' || openLogs.has(id) ||
          !(tool.record?.execution || tool.record?.preview?.length || tool.state === 'running')) continue;
        const request = Symbol();
        setOpenLogs(current => new Map(current).set(id, {state: 'loading', request, pending: []}));
        const route = '/sessions/' + sessionId + '/tools/' + id + '/output';
        void api<ToolLog>(route, 'GET', undefined, AbortSignal.timeout(5000)).then(log => {
          setOpenLogs(current => {
            const existing = current.get(id);
            const next = hydrateOpenLog(existing, request, log);
            return next && next !== existing ? new Map(current).set(id, next) : current;
          });
        }).catch(error => {
          setOpenLogs(current => {
            const existing = current.get(id);
            return existing?.state === 'loading' && existing.request === request
              ? new Map(current).set(id, {state: 'error', message: clean(String(error.message ?? error))}) : current;
          });
        });
      }
    }
  }, [sessionId, snapshot?.session.id, toolBlocks, expanded, openLogs]);

  useEffect(() => {
    if (!sessionId) {
      setWorkspaceFiles([]);
      return;
    }
    const stop = new AbortController();
    void api<string[]>('/sessions/' + sessionId + '/files?limit=200', 'GET', undefined, stop.signal)
      .then(list => { if (!stop.signal.aborted) setWorkspaceFiles(list); })
      .catch(() => {});
    return () => stop.abort();
  }, [sessionId]);

  useEffect(() => {
    const stop = new AbortController();
    const query = sessionId ? '?session=' + encodeURIComponent(sessionId) : '?workspace=' + encodeURIComponent(process.cwd());
    void api<ExtensionInfo[]>('/extensions' + query, 'GET', undefined, stop.signal)
      .then(list => { if (!stop.signal.aborted) setExtensions(list); })
      .catch(() => {});
    return () => stop.abort();
  }, [sessionId]);

  const extensionCommands = useMemo<ExtensionCommand[]>(() =>
    extensions.filter(e => e.enabled).flatMap(e => e.commands ?? []), [extensions]);

  const history = useMemo(() => renderTranscript(blocks, width, expanded, focus, openLogs, tick), [blocks, width, expanded, focus, openLogs, tick]);
  const visibleDetails = useMemo(() => [...new Set(history.filter(row => row.interactive).map(row => row.block))], [history]);
  const focused = focus && visibleDetails.includes(focus) ? focus : undefined;
  const menu = !focused && draft.text !== dismissedMenu ? matchCommands(draft.text, extensionCommands) : [];
  const activeMenuIndex = Math.min(menuIndex, Math.max(0, menu.length - 1));
  const menuFirst = Math.max(0, activeMenuIndex - commandMenuLimit + 1);
  const atMatch = useMemo(() => !focused && menu.length === 0 ? activeAtQuery(draft.text, draft.position) : undefined, [focused, menu.length, draft.text, draft.position]);
  const atTokenKey = atMatch ? `${atMatch.start}:${atMatch.query}` : undefined;
  const fileMenu = useMemo(() => {
    if (!atMatch || atTokenKey === dismissedFileToken || workspaceFiles.length === 0) return [];
    return fuzzyMatchFiles(workspaceFiles, atMatch.query, commandMenuLimit);
  }, [atMatch, atTokenKey, dismissedFileToken, workspaceFiles]);
  const activeFileIndex = Math.min(fileMenuIndex, Math.max(0, fileMenu.length - 1));
  const fileMenuFirst = Math.max(0, activeFileIndex - commandMenuLimit + 1);
  const live = useMemo(() => (snapshot?.partial.text || snapshot?.partial.reasoning)
    ? renderLiveReply(snapshot.partial.runId ?? '', snapshot.partial.text ?? '', snapshot.partial.reasoning ?? '', width, tick) : [], [snapshot?.partial, width, tick]);
  const transcript = useMemo(() => [...history, ...live], [history, live]);
  const setupRequired = !!providers && profileOptions.length === 0;
  const emptySession = !!sessionId && !!snapshot && snapshot.session.id === sessionId &&
    snapshot.messages.length === 0 && snapshot.runs.length === 0;
  const welcome = size.rows >= 14 && (!sessionId || emptySession);
  const welcomeProfile = useMemo(() => {
    if (!providers) return undefined;
    const preferred = (emptySession ? snapshot?.session.profileId : '') || draftProfileId || providers.defaultId;
    return providers.profiles.find(item => item.id === preferred) ??
      providers.profiles.find(item => item.id === providers.defaultId);
  }, [providers, emptySession, snapshot?.session.profileId, draftProfileId]);

  const topChromeRows = (welcome ? welcomeRows(width) : 2) +
    (setupRequired && !welcome ? 2 : 0) +
    (connection ? 1 : 0);
  const approval = useMemo(() => pendingApproval(snapshot), [snapshot]);
  const approvalPreview = useMemo(() => approval ? formatApprovalPreview(approval, width) : [], [approval, width]);
  const approvalRows = approval ? 2 + approvalPreview.length : 0;
  const runningSubagent = useMemo(() => activeSubagent(snapshot), [snapshot]);
  const subagentRows = runningSubagent ? 1 : 0;
  const menuRows = menu.length > 0 ? Math.min(menu.length, commandMenuLimit) : Math.min(fileMenu.length, commandMenuLimit);
  const attachRows = pendingImages.length > 0 ? 1 : 0;
  const composerRows = composerBoxRows(draft.text, width);
  const bottomChromeRows = approvalRows + subagentRows + (notice ? 1 : 0) + (unsent ? 1 : 0) + attachRows + menuRows + composerRows + 1;
  const transcriptHeight = Math.max(0, size.rows - topChromeRows - bottomChromeRows);
  const transcriptStartRow = 1 + topChromeRows;
  const menuStartRow = transcriptStartRow + transcriptHeight + approvalRows + subagentRows + (notice ? 1 : 0) + (unsent ? 1 : 0) + attachRows;
  const composerStartRow = menuStartRow + menuRows;

  const pageStep = Math.max(1, transcriptHeight - 2);
  const top = transcriptTop(transcript, transcriptHeight, anchor);

  function moveViewport(delta: number) {
    const tail = Math.max(0, transcript.length - transcriptHeight);
    const current = transcriptTop(transcript, transcriptHeight, anchor);
    const next = Math.max(0, Math.min(tail, current + delta));
    setAnchor(next === tail ? undefined : anchorAt(transcript, next));
  }
  function focusBlock(id: string, parentId?: string) {
    let rows = transcript;
    if (parentId && !expanded.has(parentId)) {
      const opened = new Set(expanded).add(parentId);
      setExpanded(opened);
      rows = renderTranscript(blocks, width, opened, id, openLogs, tick);
    }
    const line = rows.findIndex(row => row.block === id);
    if (line >= 0) setAnchor(anchorAt(rows, Math.max(0, line - 2)));
    setFocus(id);
  }
  function toggleBlock(id: string, focusToo = false) {
    const entry = details.get(id)?.entry;
    if (!entry) return;
    if (focusToo) setFocus(id);
    if (!anchor) setAnchor(anchorAt(transcript, top));
    const collapsing = expanded.has(id);
    const closing = entry.kind === 'tool' ? entry.entries : [entry];
    if (collapsing && closing.some(item => item.kind === 'call')) {
      setOpenLogs(current => {
        const next = new Map(current);
        for (const item of closing) {
          if (item.kind === 'call') next.delete(item.call.id);
        }
        return next;
      });
    }
    setExpanded(current => {
      const next = new Set(current);
      if (collapsing) {
        next.delete(id);
        for (const item of closing) next.delete(item.id);
      } else {
        next.add(id);
      }
      return next;
    });
    setNotice('');
  }
  function openTools() {
    const lastTool = toolBlocks.at(-1);
    if (lastTool) {
      focusBlock(lastTool.id);
      setNotice('');
    } else {
      setNotice('当前会话还没有工具记录。');
    }
  }
  function openThinking() {
    const lastThinking = [...details.values()].filter(target => target.entry.kind === 'reasoning').at(-1);
    if (lastThinking) {
      focusBlock(lastThinking.entry.id, lastThinking.parent?.id);
      setNotice('');
    } else {
      setNotice('当前会话还没有思考记录。');
    }
  }

  useSafeInput((input, key) => {
    if (isList) {
      if (key.upArrow) {setSelected(v => Math.max(0, v - 1)); return;}
      if (key.downArrow) {setSelected(v => Math.min(Math.max(0, listLength - 1), v + 1)); return;}
    }
    if (screen === 'home') {
      if (sessionSearching) {
        if (key.escape) {
          setSessionSearching(false);
          setSessionQuery('');
          void loadSessions('', showArchived);
          return;
        }
        if (key.return) {
          setSessionSearching(false);
          return;
        }
        if (key.backspace || key.delete) {
          const nextQ = Array.from(sessionQuery).slice(0, -1).join('');
          setSessionQuery(nextQ);
          void loadSessions(nextQ, showArchived);
          return;
        }
        if (!key.ctrl && !key.meta && input) {
          const nextQ = (sessionQuery + clean(input)).slice(0, 100);
          setSessionQuery(nextQ);
          void loadSessions(nextQ, showArchived);
        }
        return;
      }
      if (input === 'q') {exit(); return;}
      if (key.escape) {go('task'); return;}
      if (input === '/') {setSessionSearching(true); return;}
      if (input === 'n') {go('create'); return;}
      if (input === 'p') {void openProviders(); return;}
      if (input === 'r') {void loadSessions(sessionQuery, showArchived); return;}
      if (input === 'm') {void openMcp('home'); return;}
      if (input === 'v') {
        const nextArch = !showArchived;
        setShowArchived(nextArch);
        void loadSessions(sessionQuery, nextArch);
        return;
      }
      if (input === 'e' && sessions[selected]) {
        setRenamingSession(sessions[selected]);
        go('rename');
        return;
      }
      if (input === 'a' && sessions[selected]) {
        const target = sessions[selected];
        void api<Session>('/sessions/' + target.id, 'PATCH', {archived: !target.archived})
          .then(() => {
            setNotice(target.archived ? '已取消归档会话。' : '已归档会话。');
            return loadSessions(sessionQuery, showArchived);
          })
          .catch(fail);
        return;
      }
      if (key.return && sessions[selected]) openSession(sessions[selected].id);
      return;
    }
    if (screen === 'presets') {
      if (key.escape) returnToModels();
      if (key.return) {
        const preset = providerPresets[selected];
        if (!preset) {
          editProfile(blankProvider, profileReturn, 'custom');
          return;
        }
        const existing = profileOptions.find(p =>
          p.name === preset.name && p.url === preset.url && p.protocol === preset.protocol);
        editProfile(existing ?? preset, profileReturn, 'preset');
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
        editProfile(p, screen);
      } else if (input === 'd') {
        void api('/providers/default', 'PUT', {profileId: p.id}).then(() => openProviders(screen)).catch(fail);
      }
      return;
    }
    if (screen === 'mode') {
      if (key.escape) go('task');
      if (key.return && executionModes[selected]) {
        void applyMode(executionModes[selected].id);
      }
      return;
    }
    if (screen === 'mcpList') {
      if (key.escape) {closeMcp(); return;}
      if (input === 'r') {void loadMcpHealth().catch(fail); return;}
      if (input === 'e') {
        void api<MCP>('/mcp').then(cfg => {setMcp(cfg); go('mcp');}).catch(fail);
        return;
      }
      const target = mcpStatuses[selected];
      if (key.return && target && target.source === 'global') {
        void api('/mcp/servers/' + encodeURIComponent(target.name) + '/toggle', 'POST', {enabled: !target.enabled})
          .then(() => loadMcpHealth())
          .then(() => setNotice(`已${target.enabled ? '禁用' : '启用'} MCP 服务 ${clean(target.name)}`))
          .catch(fail);
      }
      return;
    }
    if (screen === 'extensions') {
      if (key.escape) go('task');
      return;
    }
    if (screen === 'diff') {
      if (key.escape) go('task');
      else if (key.pageUp || key.upArrow) setOffset(v => Math.max(0, v - (key.upArrow ? 1 : rows)));
      else if (key.pageDown || key.downArrow) setOffset(v => v + (key.downArrow ? 1 : rows));
    }
  }, {isActive: isList || screen === 'diff'});

  useMouse({
    onWheel(direction) {
      if (screen === 'task') {
        moveViewport(direction === 'up' ? -3 : 3);
      } else if (screen === 'diff') {
        setOffset(v => Math.max(0, v + (direction === 'up' ? -3 : 3)));
      } else if (isList) {
        setSelected(v => Math.max(0, Math.min(Math.max(0, listLength - 1), v + (direction === 'up' ? -1 : 1))));
      }
    },
    onClick(click) {
      if (click.button !== 'left') return;
      if (screen === 'task') {
        if (click.row >= transcriptStartRow && click.row < transcriptStartRow + transcriptHeight) {
          const hit = blockAtViewportRow(transcript, top, click.row - transcriptStartRow);
          if (hit) toggleBlock(hit, Boolean(focused));
          return;
        }
        if (menuRows > 0 && click.row >= menuStartRow && click.row < menuStartRow + menuRows) {
          if (menu.length > 0) {
            const item = menu[menuFirst + (click.row - menuStartRow)];
            if (item) {
              void sendTask(item.name).then(ok => {
                if (ok) {
                  setDraft({text: '', position: 0});
                  setMenuIndex(0);
                }
              });
            }
          } else if (atMatch && fileMenu.length > 0) {
            const picked = fileMenu[fileMenuFirst + (click.row - menuStartRow)];
            if (picked) {
              setDraft(applyAtCompletion(draft, atMatch, picked));
              setFileMenuIndex(0);
            }
          }
          return;
        }
        if (click.row >= composerStartRow && click.row < composerStartRow + composerRows && focused) {
          setFocus(undefined);
          return;
        }
        if (!welcome && anchor && click.row === 2 && click.col > Math.max(1, width - 26)) {
          setAnchor(undefined);
        }
        return;
      }
      if (isList) {
        const listStartRow = 4;
        const firstIndex = screen === 'presets' ? 0 : Math.max(0, selected - rows + 1);
        const index = firstIndex + (click.row - listStartRow);
        if (click.row >= listStartRow && index >= 0 && index < listLength) {
          if (index !== selected) {
            setSelected(index);
            return;
          }
          if (screen === 'home' && sessions[index]) {
            openSession(sessions[index].id);
          } else if (screen === 'presets') {
            const preset = providerPresets[index];
            if (!preset) editProfile(blankProvider, profileReturn, 'custom');
            else {
              const existing = profileOptions.find(p =>
                p.name === preset.name && p.url === preset.url && p.protocol === preset.protocol);
              editProfile(existing ?? preset, profileReturn, 'preset');
            }
          } else if (screen === 'mode' && executionModes[index]) {
            void applyMode(executionModes[index].id);
          } else if (screen === 'providers' || screen === 'choose') {
            const item = profileOptions[index];
            if (!item) addProvider(screen);
            else if (screen === 'choose') void chooseModel(item).catch(fail);
            else editProfile(item, screen);
          }
        }
      }
    },
  }, screen === 'task' || screen === 'diff' || isList);

  async function sendTask(input: string) {
    const command = input.trim();
    if (command === '/model') return openProviders('choose');
    if (command === '/logs') {openTools(); return true;}
    if (command === '/sessions') {await openHome(); return true;}
    if (command === '/mcp') return openMcp('task');
    if (command === '/extensions') return openExtensions();
    if (command === '/policy') return openPolicy();
    if (command === '/mode' || command.startsWith('/mode ')) {
      const arg = command.slice('/mode'.length).trim();
      if (!arg) {
        const current = snapshot?.session.mode ?? draftMode;
        const idx = executionModes.findIndex(item => item.id === current);
        go('mode');
        setSelected(idx >= 0 ? idx : 0);
        return true;
      }
      const normalized = arg === 'plan' ? 'read-only' : arg;
      if (normalized === 'read-only' || normalized === 'workspace-write' || normalized === 'full-access') {
        return applyMode(normalized);
      }
      setNotice('可选模式：read-only（或 plan）、workspace-write、full-access');
      return false;
    }
    if (command === '/undo' || command.startsWith('/undo ')) {
      if (!sessionId) {
        setNotice('开始会话后可以撤销文件改动。');
        return true;
      }
      if (busy) {
        setNotice('任务运行中，暂不可撤销文件改动。');
        return true;
      }
      const arg = command.slice('/undo'.length).trim();
      const payload = arg === 'turn' ? {scope: 'turn'} : arg ? {runId: arg} : {};
      setNotice('正在回滚工作区文件…');
      try {
        const result = await api<UndoResult>('/sessions/' + sessionId + '/undo', 'POST', payload);
        setNotice(formatUndoSummary(result));
        return true;
      } catch (e) {
        fail(e);
        return false;
      }
    }
    if (command === '/attach' || command.startsWith('/attach ')) {
      const target = command.slice('/attach'.length).trim();
      if (!target) {
        setNotice('用法：/attach <图片路径>（也可直接在消息中写 @图片路径）');
        return false;
      }
      if (pendingImages.length >= 4) {
        setNotice('每条消息最多附带 4 张图片。');
        return false;
      }
      if (!pendingImages.includes(target)) {
        setPendingImages(current => [...current, target]);
      }
      setNotice('已附带图片：' + clean(target) + '（发送消息时一并提交，Ctrl+K 可清空）');
      return true;
    }
    if (command === '/fork' || command.startsWith('/fork ')) {
      if (!sessionId) {
        setNotice('开始会话后可以分叉新会话。');
        return true;
      }
      const arg = command.slice('/fork'.length).trim();
      let throughSeq = 0;
      if (arg) {
        const parsed = Number.parseInt(arg, 10);
        if (!Number.isFinite(parsed) || parsed <= 0 || String(parsed) !== arg) {
          setNotice('用法：/fork 或 /fork <消息序号 seq>');
          return false;
        }
        throughSeq = parsed;
      }
      try {
        const forked = await api<Session>('/sessions/' + sessionId + '/fork', 'POST', throughSeq ? {throughSeq} : {});
        openSession(forked.id);
        setNotice('已分叉新会话：' + clean(forked.title) + (forked.forkSeq ? `（从 #${forked.forkSeq}）` : ''));
        return true;
      } catch (e) {
        fail(e);
        return false;
      }
    }
    if (command === '/steer' || command.startsWith('/steer ')) {
      const steerText = command.slice('/steer'.length).trim();
      if (!steerText) {
        setNotice('用法：/steer <立即转向的新指令>（运行中也可直接按 Ctrl+G 转向）');
        return false;
      }
      const running = activeRun(snapshot?.session.id === sessionId ? snapshot : undefined);
      if (!running) {
        setNotice('当前没有运行中的任务，直接发送消息即可。');
        return false;
      }
      try {
        const imagePaths = [...new Set([...pendingImages, ...extractImageAttachments(steerText)])].slice(0, 4);
        const attachments = imagePaths.map(path => ({path}));
        await api('/runs/' + running.id + '/inputs', 'POST', {
          input: steerText,
          kind: 'steering',
          submissionId: randomUUID(),
          ...(attachments.length ? {attachments} : {}),
        });
        setAnchor(undefined);
        setNotice('已发送转向指令（steering），将跳过本轮剩余未开始工具调用并立即生效。');
        setUnsent('');
        setPendingImages([]);
        return true;
      } catch (e) {
        fail(e);
        return false;
      }
    }
    if (command === '/worktree' || command.startsWith('/worktree ')) {
      if (!sessionId || !snapshot?.session.worktreeBranch) {
        setNotice('当前会话未启用 Git Worktree（可按 Esc -> n 新建会话并开启 Worktree）。');
        return true;
      }
      const arg = command.slice('/worktree'.length).trim().toLowerCase();
      if (arg === 'merge') {
        if (busy) {setNotice('任务运行中，暂不可合并 Worktree。'); return true;}
        setNotice('正在合并 Worktree 到主仓库…');
        try {
          const res = await api<{summary: string}>('/sessions/' + sessionId + '/worktree/merge', 'POST');
          setNotice('Worktree 已合并：' + clean(res.summary));
          return true;
        } catch (e) {fail(e); return false;}
      }
      if (arg === 'cleanup' || arg === 'remove' || arg === 'delete') {
        if (busy) {setNotice('任务运行中，暂不可清理 Worktree。'); return true;}
        try {
          await api<Session>('/sessions/' + sessionId + '/worktree', 'DELETE');
          await openHome();
          setNotice('Worktree 已清理并归档原会话。');
          return true;
        } catch (e) {fail(e); return false;}
      }
      setNotice(`Worktree 分支：${clean(snapshot.session.worktreeBranch)} · 用法：/worktree merge 或 /worktree cleanup`);
      return true;
    }
    if (command === '/diff') {
      if (sessionId) await openDiff();
      else setNotice('开始会话后可以查看 Git diff。');
      return true;
    }
    if (command === '/compact') {
      if (!sessionId) {
        setNotice('开始会话后可以压缩上下文。');
        return true;
      }
      if (busy) {
        setNotice('任务运行中，暂不可手动压缩上下文。');
        return true;
      }
      setNotice('正在压缩上下文…');
      try {
        await api<Compaction>('/sessions/' + sessionId + '/compact', 'POST');
        setNotice('上下文已压缩。');
        return true;
      } catch (e) {
        fail(e);
        return false;
      }
    }
    try {
      if (command === '/setup') {
        await refreshProviders();
        addProvider('task');
        return true;
      }
      const expandedExtPrompt = expandExtensionCommand(command, extensionCommands);
      if (expandedExtPrompt !== undefined) {
        input = expandedExtPrompt;
      } else if (matchCommands(command, extensionCommands).length > 0) {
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
        const created = await api<Session>('/sessions', 'POST', {workspace: process.cwd(), profileId, mode: draftMode});
        id = created.id;
        setSessionId(id);
      }
      const imagePaths = [...new Set([...pendingImages, ...extractImageAttachments(input)])].slice(0, 4);
      const attachments = imagePaths.map(path => ({path}));
      const running = activeRun(snapshot?.session.id === id ? snapshot : undefined);
      if (running) {
        try {
          await api('/runs/' + running.id + '/inputs', 'POST', {input, submissionId: randomUUID(), ...(attachments.length ? {attachments} : {})});
          setAnchor(undefined); setNotice('已提交补充指令，将在下一轮生效。'); setUnsent(''); setPendingImages([]);
          return true;
        } catch (error) {
          if (!(error instanceof ApiError) || error.status !== 409) throw error;
          // The run finished concurrently; fall back to submitting a new run.
        }
      }
      await api('/sessions/' + id + '/runs', 'POST', {input, submissionId: randomUUID(), ...(attachments.length ? {attachments} : {})});
      setAnchor(undefined); setNotice(''); setUnsent(''); setPendingImages([]);
      return true;
    } catch (e) {fail(e); return false;}
  }

  async function resolveApproval(item: Approval, scope: ApprovalScope) {
    const note = draft.text.trim();
    const approve = scope !== 'deny';
    try {
      const rule = (scope === 'allow_session' || scope === 'allow_always') ? (item.suggestedRule ?? '') : '';
      await api<Approval>('/approvals/' + item.id, 'POST', {approve, scope, rule, note});
      if (note) setDraft({text: '', position: 0});
      const label = scope === 'allow_session'
        ? `已在本会话允许 ${clean(rule || item.tool)}，继续执行…`
        : scope === 'allow_always'
          ? `已永久允许 ${clean(rule || item.tool)}，继续执行…`
          : approve ? '已批准该调用，继续执行…' : '已拒绝该调用。';
      setNotice(label);
    } catch (e) {fail(e);}
  }

  function taskKeys(input: string, key: Key) {
    if (focused && (key.escape || (key.ctrl && input === 'l'))) {setFocus(undefined); return true;}
    if (key.escape) {void openHome(); return true;}
    if (key.shift && key.tab) {
      const current = snapshot?.session.mode ?? draftMode;
      void applyMode(nextMode(current));
      return true;
    }
    if (key.pageUp || (key.ctrl && input === 'u')) {moveViewport(-pageStep); return true;}
    if (key.pageDown || (key.ctrl && input === 'd')) {moveViewport(pageStep); return true;}
    if (key.end && (anchor || !draft.text || focused)) {setAnchor(undefined); return true;}
    if (key.home) {moveViewport(-transcript.length); return true;}
    if ((key.upArrow || key.downArrow) && !focused) {moveViewport(key.upArrow ? -1 : 1); return true;}
    if (key.ctrl && input === 'd') {if (sessionId) void openDiff(); return true;}
    if (key.ctrl && input === 'l') {openTools(); return true;}
    if (key.ctrl && input === 'r') {openThinking(); return true;}
    if (key.ctrl && input === 'o') {void openProviders('choose'); return true;}
    if (key.ctrl && input === 'k' && pendingImages.length > 0) {
      setPendingImages([]); setNotice('已清空待发送图片附件。'); return true;
    }
    if (key.ctrl && input === 'y' && approval) {
      void resolveApproval(approval, 'allow_once'); return true;
    }
    if (key.ctrl && input === 's' && approval) {
      void resolveApproval(approval, 'allow_session'); return true;
    }
    if (key.ctrl && input === 'a' && approval) {
      void resolveApproval(approval, 'allow_always'); return true;
    }
    if (key.ctrl && input === 'n' && approval) {
      void resolveApproval(approval, 'deny'); return true;
    }
    if (key.ctrl && input === 'x' && last && busy) {
      void api('/runs/' + last.id + '/cancel', 'POST').catch(fail); return true;
    }
    if (key.ctrl && input === 'g' && busy && draft.text.trim()) {
      const text = draft.text.trim();
      void sendTask('/steer ' + text).then(ok => {
        if (ok) setDraft({text: '', position: 0});
      });
      return true;
    }
    if (!focused) return false;
    if (key.upArrow || key.downArrow) {
      const index = visibleDetails.indexOf(focused);
      const next = visibleDetails[index + (key.upArrow ? -1 : 1)];
      if (next) focusBlock(next);
    } else if (key.return) {
      toggleBlock(focused, true);
    }
    return true;
  }

  const banner = <Box height={1} justifyContent="space-between">
    <Text bold color={palette.brand}>Cobo</Text>
    <Text color={palette.muted}>本机编码工作台</Text>
  </Box>;
  const rule = <Box height={1}><Text color={palette.divider}>{'─'.repeat(width)}</Text></Box>;
  const warning = notice ? <Box height={1}><Text color={palette.warning} wrap="truncate-end">{notice}</Text></Box> : null;

  if (screen === 'home') {
    const first = Math.max(0, selected - rows + 1);
    return <Box flexDirection="column" height={size.rows} paddingX={1}>
      {banner}
      <Box height={1} justifyContent="space-between">
        <Text bold color={palette.accentBright}>
          {showArchived ? '已归档会话' : '会话'}
          {sessionSearching ? ` · 搜索：${clean(sessionQuery)}▏` : sessionQuery ? ` · 过滤：${clean(sessionQuery)}` : ''}
        </Text>
        <Text color={palette.muted}>{sessions.length} 项</Text>
      </Box>
      {rule}
      <Box flexDirection="column" flexGrow={1}>
        {sessions.length === 0 && <Text color={palette.muted}>
          {sessionQuery ? '没有匹配的会话。按 / 修改搜索或 Esc 清除。' : showArchived ? '没有已归档的会话。按 v 返回活跃会话。' : '还没有会话。按 Esc 返回聊天，或按 n 选择其他工作区。'}
        </Text>}
        {sessions.slice(first, first + rows).map((s, i) => {
          const active = i + first === selected;
          return <Text key={s.id} wrap="truncate-end" color={active ? palette.accentBright : undefined}>
            {active ? '› ' : '  '}{clean(s.title)}
            {s.worktreeBranch ? <Text color={palette.accent}> [wt:{clean(s.worktreeBranch)}]</Text> : ''}
            {s.parentId ? <Text color={palette.muted}> [fork]</Text> : ''}
            {s.archived ? <Text color={palette.warning}> [已归档]</Text> : ''}
            <Text color={palette.muted}>  {shortenPath(s.workspace)}</Text>
          </Text>;
        })}
      </Box>
      {warning && <Box paddingX={1}>{warning}</Box>}
      <HintBar items={sessionSearching
        ? [['输入', '筛选'], ['Enter', '确认'], ['Esc', '清除搜索']]
        : [['↑↓', '选择'], ['Enter', '打开'], ['/', '搜索'], ['e', '重命名'], ['a', showArchived ? '取消归档' : '归档'], ['v', showArchived ? '活跃' : '已归档'], ['n', '新建'], ['p', '模型'], ['m', 'MCP'], ['Esc', '聊天'], ['q', '退出']]}/>
    </Box>;
  }
  if (screen === 'rename' && renamingSession) return <Form title="重命名会话" rows={size.rows}
    fields={[{name: 'title', label: '新标题'}]}
    initial={{title: renamingSession.title}} close={() => void openHome()}
    save={async values => {
      const updated = await api<Session>('/sessions/' + renamingSession.id, 'PATCH', {title: values.title});
      if (snapshot?.session.id === updated.id) {
        setSnapshot(current => current && ({...current, session: updated}));
      }
      await openHome();
    }}/>;
  if (screen === 'create') return <Form title="新建会话" rows={size.rows}
    fields={[
      {name: 'workspace', label: '工作区路径'},
      {name: 'title', label: '标题（可选）'},
      {name: 'worktree', label: '创建独立 Git Worktree（true / false）'},
    ]}
    initial={{workspace: process.cwd(), title: '', worktree: 'false'}} close={() => void openHome()}
    save={async values => {
      const wt = (values.worktree ?? '').trim().toLowerCase();
      if (wt !== '' && wt !== 'true' && wt !== 'false') throw new Error('Git Worktree 请填 true 或 false。');
      const s = await api<Session>('/sessions', 'POST', {
        workspace: values.workspace,
        title: values.title,
        worktree: wt === 'true',
      });
      openSession(s.id);
    }}/>;
  if (screen === 'providers' || screen === 'choose') {
    const first = Math.max(0, selected - rows + 1);
    const adding = selected === profileOptions.length;
    return <Box flexDirection="column" height={size.rows} paddingX={1}>
      {banner}
      <Box height={1}><Text bold color={palette.accentBright}>{screen === 'choose' ? '/model · 选择模型或添加提供商' : '模型提供商'}</Text></Box>
      {rule}
      <Box flexDirection="column" flexGrow={1}>
        {profileOptions.slice(first, first + rows).map((p, i) => {
          const active = first + i === selected;
          return <Text key={p.id} wrap="truncate-end" color={active ? palette.accentBright : undefined}>
            {active ? '› ' : '  '}{clean(p.name)} / {clean(p.model)}
            <Text color={palette.muted}>  [{p.protocol}]</Text>
            {p.id === providers?.defaultId ? <Text color={palette.success}> · 默认</Text> : ''}
          </Text>;
        })}
        {profileOptions.length < first + rows && <Text color={adding ? palette.accentBright : palette.secondary}>
          {adding ? '› ' : '  '}+ 添加提供商
        </Text>}
      </Box>
      {warning && <Box paddingX={1}>{warning}</Box>}
      <HintBar items={screen === 'choose'
        ? [['↑↓', '移动'], ['Enter', '确认'], ['n', '添加'], ['e', '编辑'], ['d', '设默认'], ['Esc', '返回']]
        : [['↑↓', '移动'], ['Enter', '编辑/添加'], ['n', '添加'], ['d', '设默认'], ['Esc', '返回']]}/>
    </Box>;
  }
  if (screen === 'presets') {
    return <Box flexDirection="column" height={size.rows} paddingX={1}>
      {banner}
      <Box height={1}><Text bold color={palette.accentBright}>选择提供商</Text></Box>
      {rule}
      <Box flexDirection="column" flexGrow={1}>
        {providerPresets.map((item, i) => <Text key={item.name} color={selected === i ? palette.accentBright : undefined}>
          {selected === i ? '› ' : '  '}{item.name} <Text color={palette.muted}>· {item.model}</Text>
        </Text>)}
        <Text color={selected === providerPresets.length ? palette.accentBright : palette.secondary}>
          {selected === providerPresets.length ? '› ' : '  '}自定义提供商
        </Text>
      </Box>
      <HintBar items={[['↑↓', '选择'], ['Enter', '继续'], ['Esc', '返回']]}/>
    </Box>;
  }
  if (screen === 'profile') {
    const keyOnly = profileMode === 'preset';
    const initial: Values = {
      name: profile.name, protocol: profile.protocol, url: profile.url, model: profile.model,
      key: '', context: String(profile.context), output: String(profile.output),
    };
    function payload(v: Values) {
      const {key, ...rest} = v;
      if (keyOnly) {
        const secret = key.trim();
        if (!secret || secret === '-') throw new Error('请输入 API Key。');
        return {profile, key: secret, clearKey: false};
      }
      return {profile: {...profile, ...rest, context: Number(v.context), output: Number(v.output)}, key: key === '-' ? '' : key.trim(), clearKey: key === '-'};
    }
    return <Box flexDirection="column" height={size.rows}>
      {keyOnly && <Box paddingX={1}><Text color={palette.muted}>{profile.model} · {profile.url}</Text></Box>}
      <Form title={keyOnly ? profile.name : profile.id ? '编辑提供商' : '新增提供商'}
        fields={keyOnly ? providerFields.filter(field => field.name === 'key') : providerFields} initial={initial}
        hint={keyOnly ? 'Enter 保存 · Ctrl+T 测试 · Esc 返回' : '协议填 chat-completions、responses 或 anthropic · Key 留空沿用，填 - 清除 · Ctrl+L 查模型 · Ctrl+N 选模型 · Ctrl+T 测试 · Ctrl+S 保存'}
        close={() => {if (profileMode === 'edit') returnToModels(); else go('presets');}}
        save={async v => {
          const saved = await api<Profile>('/providers', 'PUT', payload(v));
          if (!providers?.defaultId) await api('/providers/default', 'PUT', {profileId: saved.id});
          if (profileReturn === 'task' || (profileReturn === 'choose' && profileMode !== 'edit')) {
            await refreshProviders();
            await chooseModel(saved);
          } else await openProviders(profileReturn);
        }}
        extra={(key, v) => {
          if (key === 't') return Promise.resolve().then(() => api<Probe>('/providers/test', 'POST', payload(v))).then(result => {
            setNotice('文本 ' + (result.text ? '通过' : '未通过') + ' · 流式 ' + (result.streaming ? '通过' : '未验证') +
              ' · 工具 ' + (result.tools ? '通过' : '未验证') + (result.detail ? ' · ' + clean(result.detail) : ''));
          });
          if (keyOnly) return;
          if (key === 'l') return api<string[]>('/providers/models', 'POST', payload(v)).then(list => {
            setModels(list); setNextModel(0);
            setNotice(list.length === 0 ? '未返回模型，可手动输入 ID。' : '已读取 ' + list.length + ' 个模型。按 Ctrl+N 选择。');
          });
          if (key === 'n' && models.length) {
            const name = models[nextModel % models.length]; setNextModel(nextModel + 1);
            setNotice('选择 ' + clean(name)); return Promise.resolve({...v, model: name});
          }
        }}/>
      {warning && <Box paddingX={1}>{warning}</Box>}
    </Box>;
  }
  if (screen === 'mcpList') {
    const first = Math.max(0, selected - rows + 1);
    return <Box flexDirection="column" height={size.rows} paddingX={1}>
      {banner}
      <Box height={1} justifyContent="space-between">
        <Text bold color={palette.accentBright}>/mcp · 多 MCP 服务与健康状态</Text>
        <Text color={palette.muted}>{mcpStatuses.length} 个服务</Text>
      </Box>
      {rule}
      <Box flexDirection="column" flexGrow={1}>
        {mcpStatuses.slice(first, first + rows).map((srv, i) => {
          const active = first + i === selected;
          const badge = !srv.enabled ? '已禁用' : srv.healthy ? `正常 (${srv.tools?.length ?? 0} 工具 · ${srv.latencyMs ?? 0}ms)` : `异常 · ${clean(srv.error ?? '')}`;
          return <Text key={srv.name} wrap="truncate-end" color={active ? palette.accentBright : undefined}>
            {active ? '› ' : '  '}{clean(srv.name)} <Text color={palette.muted}>[{srv.transport}/{srv.source ?? 'global'}]</Text>{' '}
            <Text color={!srv.enabled ? palette.muted : srv.healthy ? palette.success : palette.danger}>{badge}</Text>
          </Text>;
        })}
      </Box>
      {warning && <Box paddingX={1}>{warning}</Box>}
      <HintBar items={[['↑↓', '选择'], ['Enter', '启停(全局)'], ['r', '刷新健康'], ['e', '编辑 stdio'], ['Esc', '返回']]}/>
    </Box>;
  }
  if (screen === 'extensions') {
    const first = Math.max(0, selected - rows + 1);
    return <Box flexDirection="column" height={size.rows} paddingX={1}>
      {banner}
      <Box height={1} justifyContent="space-between">
        <Text bold color={palette.accentBright}>/extensions · 已加载扩展</Text>
        <Text color={palette.muted}>{extensions.length} 个扩展</Text>
      </Box>
      {rule}
      <Box flexDirection="column" flexGrow={1}>
        {extensions.length === 0 && <Text color={palette.muted}>未发现扩展。可在 .cobo/extensions/&lt;name&gt;/extension.json 中添加本地扩展。</Text>}
        {extensions.slice(first, first + rows).map((ext, i) => {
          const active = first + i === selected;
          const summary = [
            ext.tools?.length ? `${ext.tools.length} 工具` : '',
            ext.commands?.length ? ext.commands.map(c => c.name).join(' ') : '',
            ext.hooks?.length ? `hooks:${ext.hooks.join(',')}` : '',
          ].filter(Boolean).join(' · ');
          return <Text key={ext.name} wrap="truncate-end" color={active ? palette.accentBright : undefined}>
            {active ? '› ' : '  '}{clean(ext.name)} <Text color={palette.muted}>[{ext.source}]</Text>
            {!ext.enabled ? <Text color={palette.warning}> [已禁用]</Text> : ''}
            {summary ? <Text color={palette.secondary}>  {clean(summary)}</Text> : ''}
          </Text>;
        })}
      </Box>
      {warning && <Box paddingX={1}>{warning}</Box>}
      <HintBar items={[['↑↓', '浏览'], ['Esc', '返回']]}/>
    </Box>;
  }
  if (screen === 'mcp') return <Form title="MCP · 本地 stdio 服务" rows={size.rows}
    fields={[{name: 'name', label: '名称'}, {name: 'command', label: '可执行文件（留空禁用）'}, {name: 'args', label: '参数 JSON 数组'}]}
    initial={{name: mcp.name, command: mcp.command, args: JSON.stringify(mcp.args ?? [])}}
    close={closeMcp} save={async v => {
      const args: unknown = JSON.parse(v.args || '[]');
      if (!Array.isArray(args) || !args.every(x => typeof x === 'string')) throw new Error('参数必须是字符串的 JSON 数组。');
      await api('/mcp', 'PUT', {...v, args}); closeMcp();
    }}/>;
  if (screen === 'policy') {
    const splitCsv = (raw: string) => raw.split(',').map(item => item.trim()).filter(Boolean);
    return <Form title="工具与沙箱策略（/policy）" rows={size.rows}
      fields={[
        {name: 'disabled', label: '禁用工具（逗号分隔）'},
        {name: 'requireApproval', label: '需审批规则（工具名 / writes / external / run_command:前缀）'},
        {name: 'allow', label: '永久允许规则（工具名 / run_command:前缀）'},
        {name: 'allowNetwork', label: '沙箱允许外网（true / false）'},
      ]}
      initial={{
        disabled: (policy.disabled ?? []).join(', '),
        requireApproval: (policy.requireApproval ?? []).join(', '),
        allow: (policy.allow ?? []).join(', '),
        allowNetwork: policy.allowNetwork ? 'true' : 'false',
      }}
      hint="↑↓ 切换字段 · Ctrl+S 保存 · Esc 返回（改动从下一次 Run 生效）"
      close={() => go('task')}
      save={async v => {
        const net = v.allowNetwork.trim().toLowerCase();
        if (net !== '' && net !== 'true' && net !== 'false') throw new Error('沙箱允许外网请填 true 或 false。');
        const nextPolicy: ToolPolicy = {
          disabled: splitCsv(v.disabled),
          requireApproval: splitCsv(v.requireApproval),
          allow: splitCsv(v.allow),
          allowNetwork: net === 'true',
        };
        await api('/tools/policy', 'PUT', nextPolicy);
        setPolicy(nextPolicy);
        go('task');
        setNotice('工具与沙箱策略已保存。');
      }}/>;
  }
  if (screen === 'mode') {
    const current = snapshot?.session.mode ?? draftMode;
    return <Box flexDirection="column" height={size.rows} paddingX={1}>
      {banner}
      <Box height={1}><Text bold color={palette.accentBright}>/mode · 选择执行模式</Text></Box>
      {rule}
      <Box flexDirection="column" flexGrow={1}>
        {executionModes.map((item, i) => <Text key={item.id} wrap="truncate-end" color={selected === i ? palette.accentBright : undefined}>
          {selected === i ? '› ' : '  '}{item.label} <Text color={palette.muted}>[{item.id}]</Text>
          {item.id === current ? <Text color={palette.success}> · 当前</Text> : ''}
          <Text color={palette.muted}>  {item.description}</Text>
        </Text>)}
      </Box>
      {warning && <Box paddingX={1}>{warning}</Box>}
      <HintBar items={[['↑↓', '选择'], ['Enter', '确认'], ['Esc', '返回']]}/>
    </Box>;
  }
  if (screen === 'diff') {
    const diff = clean(detail.trim() || '没有 Git 差异。').replaceAll('\t', '    ');
    const lines = wrapAnsi(diff, width, {hard: true, trim: false}).split('\n');
    const first = Math.min(Math.max(0, lines.length - rows), offset);
    return <Box flexDirection="column" height={size.rows} paddingX={1}>
      {banner}
      <Box height={1}><Text bold color={palette.accentBright}>Git diff</Text></Box>
      {rule}
      <Box flexDirection="column" flexGrow={1} overflow="hidden">
        {lines.slice(first, first + rows).map((line, i) => <Text wrap="truncate-end" key={i}>{styleDiffLine(line) || ' '}</Text>)}
      </Box>
      <HintBar items={[['↑↓/滚轮/PgUp/PgDn', '滚动'], ['Esc', '返回']]}/>
    </Box>;
  }

  const activeTitle = clean(snapshot?.session.title ?? (sessionId ? '正在打开会话…' : '新对话'));
  const activeWorkspace = shortenPath(snapshot?.session.workspace ?? process.cwd());
  const activeMode = snapshot?.session.mode ?? draftMode;
  const modeColor = activeMode === 'read-only' ? palette.accentBright : activeMode === 'full-access' ? palette.danger : palette.muted;
  const statusColor = busy ? palette.warning : last?.error ? palette.danger : palette.success;
  const statusGlyph = busy ? spinnerFrame(tick) : last?.error ? '✕' : last ? '✓' : '●';
  const phaseText = last?.state === 'running' && snapshot?.partial.phase
    ? `${phases[snapshot.partial.phase] ?? states[last.state]}${snapshot.partial.phase === 'retrying' && snapshot.partial.attempt ? ' #' + snapshot.partial.attempt : ''}`
    : last ? (states[last.state] ?? last.state) : '';
  const activeProfile = useMemo(() => {
    if (!providers) return undefined;
    const preferred = snapshot?.session.profileId || draftProfileId || providers.defaultId;
    return providers.profiles.find(item => item.id === preferred) ??
      providers.profiles.find(item => item.id === providers.defaultId);
  }, [providers, snapshot?.session.profileId, draftProfileId]);
  const usageBadge = useMemo(() => formatUsageBadge(snapshot, activeProfile?.context ?? 0), [snapshot, activeProfile?.context]);
  const statusSummary = last
    ? `${statusGlyph} ${phaseText} · ${clean(last.model)}${usageBadge ? ' · ' + usageBadge : ''}${spent ? ' · ' + spent : ''}${last.error ? ' · ' + clean(last.error) : ''}`
    : (welcomeProfile ? `${clean(welcomeProfile.model)}` : '');
  const scrollBadge = anchor && transcript.length > transcriptHeight
    ? ` ↑ ${Math.round(((top + transcriptHeight) / Math.max(1, transcript.length)) * 100)}% · End 回到最新 `
    : '';
  const dividerDashCount = Math.max(0, width - stringWidth(scrollBadge));

  const footerItems: Array<[string, string]> = menu.length > 0
    ? [['↑↓', '选择'], ['Tab', '补全'], ['Enter/点击', '执行'], ['Esc', '收起']]
    : fileMenu.length > 0
      ? [['↑↓', '选文件'], ['Tab/Enter', '插入 @file'], ['Esc', '收起']]
      : focused
      ? [['↑↓', '切换记录'], ['Enter/点击', '展开收起'], ['Esc', '回到输入'], ['PgUp/Dn', '翻页']]
      : [
          ...(approval ? [['Ctrl+Y', '本次'], ['Ctrl+S', '本会话'], ['Ctrl+A', '永久'], ['Ctrl+N', '拒绝']] as Array<[string, string]> : []),
          ['Enter', busy ? '补充指令' : '发送'],
          ...(busy ? [['Ctrl+G', '立即转向'] as [string, string]] : []),
          ['Shift+Tab', '切模式'],
          ['/', '命令'],
          ['点击', '展开/收起'],
          ['滚轮/PgUpDn', '滚动'],
          ...(anchor ? [['End', '回底部'] as [string, string]] : []),
          ...(sessionId ? [['Ctrl+L', '工具'], ['Ctrl+R', '思考'], ...(busy ? [['Ctrl+X', '取消'] as [string, string]] : [])] as Array<[string, string]> : []),
          ['Esc', '会话'],
        ];

  return <Box flexDirection="column" height={size.rows} paddingX={1}>
    {welcome
      ? <Welcome profile={welcomeProfile} providers={providers} providersReady={providersReady}
          workspace={snapshot?.session.id === sessionId ? snapshot.session.workspace : process.cwd()} width={width}/>
      : <>
        <Box height={1} justifyContent="space-between">
          <Box flexShrink={1}>
            <Text wrap="truncate-end">
              <Text bold color={palette.brand}>Cobo</Text>
              <Text color={modeColor}> [{modeLabel(activeMode)}]</Text>
              {snapshot?.session.worktreeBranch && <Text color={palette.accent}> [wt:{clean(snapshot.session.worktreeBranch)}]</Text>}
              {snapshot?.session.parentId && <Text color={palette.muted}> [fork]</Text>}
              <Text color={palette.secondary}> · {activeTitle}</Text>
              <Text color={palette.muted}>  {activeWorkspace}</Text>
            </Text>
          </Box>
          {statusSummary && <Box flexShrink={0} marginLeft={1}>
            <Text wrap="truncate-end" color={last ? statusColor : palette.muted}>{statusSummary}</Text>
          </Box>}
        </Box>
        <Box height={1}>
          <Text wrap="truncate-end">
            <Text color={palette.divider}>{'─'.repeat(dividerDashCount)}</Text>
            {scrollBadge && <Text color={palette.accentBright}>{scrollBadge}</Text>}
          </Text>
        </Box>
      </>}
    {setupRequired && !welcome && <Box flexDirection="column" height={2}>
      <Text bold color={palette.warning}>Setup Required</Text>
      <Text wrap="truncate-end">输入 <Text color={palette.accent}>/setup</Text> 添加第一个模型提供商。</Text>
    </Box>}
    {connection && <Box height={1}><Text wrap="truncate-end" color={palette.warning}>尝试重连 · {connection}</Text></Box>}
    <Box flexDirection="column" height={transcriptHeight} overflow="hidden">
      {transcript.slice(top, top + transcriptHeight).map(row => <Text key={row.block + ':' + row.line} wrap="truncate-end">{row.text || ' '}</Text>)}
    </Box>
    {approval && <Box flexDirection="column" height={approvalRows}>
      <Text bold color={palette.warning} wrap="truncate-end">◌ 待批准 · {clean(approval.tool)}{approval.reason ? ' · ' + clean(approval.reason) : ''}</Text>
      {approvalPreview.map((line, i) => <Text key={i} wrap="truncate-end">{line || ' '}</Text>)}
      <Text color={palette.muted} wrap="truncate-end">
        Ctrl+Y 仅本次 · Ctrl+S 本会话允许{approval.suggestedRule ? ' (' + clean(approval.suggestedRule) + ')' : ''} · Ctrl+A 永久允许 · Ctrl+N 拒绝
      </Text>
    </Box>}
    {runningSubagent && <Box height={1}>
      <Text color={palette.accentBright} wrap="truncate-end">
        {spinnerFrame(tick)} 子 Agent [{clean(runningSubagent.role)}] · {clean(runningSubagent.model)}
        {runningSubagent.turn ? ` · Turn ${runningSubagent.turn}` : ''}
        {runningSubagent.detail ? ' · ' + clean(runningSubagent.detail) : ''}
      </Text>
    </Box>}
    {notice && <Box height={1}><Text color={palette.warning} wrap="truncate-end">{notice}</Text></Box>}
    {unsent && <Box height={1}><Text color={palette.muted} wrap="truncate-end">↑ 取回未发送的消息</Text></Box>}
    {pendingImages.length > 0 && <Box height={1}>
      <Text color={palette.accentBright} wrap="truncate-end">
        附件：{pendingImages.map(clean).join(' · ')} <Text color={palette.muted}>（Ctrl+K 清空）</Text>
      </Text>
    </Box>}
    <Composer submit={sendTask} shortcuts={taskKeys} unsent={unsent} draft={draft}
      change={value => {
        setDraft(value);
        if (value.text !== draft.text) {
          setDismissedMenu(undefined);
          setDismissedFileToken(undefined);
        }
      }}
      menu={menu} menuIndex={menuIndex} onMenuIndex={setMenuIndex}
      dismiss={() => setDismissedMenu(draft.text)}
      fileMenu={fileMenu} fileMenuIndex={fileMenuIndex} onFileMenuIndex={setFileMenuIndex}
      onPickFile={picked => {
        if (atMatch) {
          setDraft(applyAtCompletion(draft, atMatch, picked));
          setFileMenuIndex(0);
        }
      }}
      dismissFileMenu={() => setDismissedFileToken(atTokenKey)}
      width={width} focused={!focused}/>
    <HintBar items={footerItems}/>
  </Box>;
}

if (!process.stdin.isTTY || !process.stdout.isTTY) {
  console.error('Cobo TUI 需要交互式终端。');
  process.exitCode = 1;
} else {
  await render(<App/>).waitUntilExit();
}
