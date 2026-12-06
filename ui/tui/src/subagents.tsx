import React, {useMemo, useRef, useState} from 'react';
import {randomUUID} from 'node:crypto';
import {Box, Text, type Key} from 'ink';
import {api, clean, subagentPath, type Message, type SubagentEvent} from './api.js';
import {menuWindowStart} from './conversationLayout.js';
import {Composer, composerBoxRows, type Draft} from './forms.js';
import {useMouse, useSafeInput} from './mouse.js';
import {isSubagentRunning} from './sessionEvents.js';
import {palette, spinnerFrame} from './theme.js';
import {anchorAt, blockAtViewportRow, buildTranscript, renderLiveReply, renderTranscript, renderTranscriptLine, transcriptTop, type TranscriptAnchor} from './transcript.js';
import {readSubagentHistory, useSubagentHistory} from './useSubagentHistory.js';

const statuses: Record<string, string> = {
  queued: '排队中', started: '启动中', running: '运行中', completed: '已完成',
  failed: '失败', cancelled: '已取消', interrupted: '已中断',
};
const details: Record<string, string> = {
  'turn limit reached': '已达到子 Agent 的轮数上限。',
  'Turn budget reached. The final report may be incomplete.': '已用完轮数预算，汇报中可能还有未完成的部分。',
};

function statusLabel(agent: SubagentEvent) {
  return statuses[agent.phase] ?? clean(agent.phase);
}

export function SubagentStatusLine({agents, tick}: {agents: SubagentEvent[]; tick: number}) {
  const counts = new Map<string, number>();
  for (const agent of agents) {
    const phase = agent.phase === 'started' ? 'running' : agent.phase;
    counts.set(phase, (counts.get(phase) ?? 0) + 1);
  }
  return <Box height={1}>
    <Text color={palette.accentBright} wrap="truncate-end">
      {counts.has('running') || counts.has('queued') ? spinnerFrame(tick) : '›'} 子 Agent
      {Object.entries(statuses).map(([phase, label]) => counts.has(phase) ? ` · ${counts.get(phase)} ${label}` : '')}
      <Text color={palette.muted}> · 点击查看</Text>
    </Text>
  </Box>;
}

type ScreenProps = {sessionId: string; rows: number; width: number; tick: number};
const emptyDraft: Draft = {text: '', position: 0};

export function Subagents({sessionId, agents, rows, width, tick, close}: ScreenProps & {
  agents: SubagentEvent[]; close: () => void;
}) {
  const [selectedId, setSelectedId] = useState<string>();
  const [detailId, setDetailId] = useState<string>();
  const [drafts, setDrafts] = useState<ReadonlyMap<string, Draft>>(() => new Map());
  const sorted = useMemo(() => {
    const running: SubagentEvent[] = [];
    const finished: SubagentEvent[] = [];
    for (let i = agents.length - 1; i >= 0; i--) {
      (isSubagentRunning(agents[i]) ? running : finished).push(agents[i]);
    }
    return running.concat(finished);
  }, [agents]);
  const detail = sorted.find(agent => agent.id === detailId);
  const selected = Math.max(0, sorted.findIndex(agent => agent.id === selectedId));
  const visible = Math.max(0, rows - (rows > 2 ? 2 : 1));
  const start = menuWindowStart(selected, Math.max(1, visible));

  function move(delta: number) {
    const index = Math.max(0, Math.min(sorted.length - 1, selected + delta));
    setSelectedId(sorted[index]?.id);
  }
  function open(agent?: SubagentEvent) {
    if (!agent) return;
    setSelectedId(agent.id);
    setDetailId(agent.id);
  }

  useSafeInput((_input, key) => {
    if (key.escape) close();
    else if (key.upArrow || key.downArrow) move(key.upArrow ? -1 : 1);
    else if (key.pageUp || key.pageDown) move(key.pageUp ? -visible : visible);
    else if (key.return) open(sorted[selected]);
  }, {isActive: !detail});
  useMouse({
    onWheel: direction => move(direction === 'up' ? -1 : 1),
    onClick: click => {
      if (click.button === 'left' && click.row >= 2 && click.row < 2 + visible) {
        open(sorted[start + click.row - 2]);
      }
    },
  }, !detail);

  if (detail) return <SubagentDetail key={detail.id} agent={detail} sessionId={sessionId}
    rows={rows} width={width} tick={tick} close={() => setDetailId(undefined)}
    draft={drafts.get(detail.id) ?? emptyDraft} changeDraft={draft => setDrafts(current => {
      const next = new Map(current);
      if (draft.text) next.set(detail.id, draft);
      else next.delete(detail.id);
      return next;
    })}/>;

  return <Box height={rows} paddingX={1} flexDirection="column">
    <Text bold color={palette.accentBright} wrap="truncate-end">子 Agent · {sorted.length}</Text>
    <Box height={visible} flexDirection="column" overflow="hidden">
      {sorted.length === 0 && <Text color={palette.muted}>本会话暂无子 Agent。</Text>}
      {sorted.slice(start, start + visible).map((agent, index) => {
        const active = start + index === selected;
        const task = agent.task || agent.summary || agent.detail;
        return <Text key={agent.id} wrap="truncate-end" color={active ? palette.accentBright : palette.secondary}>
          {active ? '› ' : '  '}[{clean(agent.role)}] · {statusLabel(agent)}
          {task ? ' · ' + clean(task).replace(/\s+/g, ' ') : ''}
        </Text>;
      })}
    </Box>
    {rows > 2 && <Text wrap="truncate-end" color={palette.muted}>↑↓ 选择 · Enter/点击 查看 · Esc 返回主会话</Text>}
  </Box>;
}

function SubagentDetail({agent, sessionId, rows, width, tick, close, draft, changeDraft}: ScreenProps & {
  agent: SubagentEvent; close: () => void; draft: Draft; changeDraft: (value: Draft) => void;
}) {
  const {snapshot, connection} = useSubagentHistory(sessionId, agent.id);
  const status = snapshot?.agent ?? agent;
  const phase = status.phase;
  const events = snapshot?.events;
  const legacy = snapshot?.legacy;
  const task = legacy ? status.task : undefined;
  const report = legacy ? snapshot.report || status.summary : undefined;
  const history = useMemo(() => readSubagentHistory(events, phase), [events, phase]);
  const blocks = useMemo(() => {
    if (legacy) {
      const messages: Message[] = [];
      if (task) messages.push({seq: 1, role: 'user', text: task});
      if (report) messages.push({seq: 2, role: 'assistant', text: report});
      return buildTranscript(messages, []);
    }
    return buildTranscript(history.messages, history.tools, history.compactions);
  }, [history, legacy, task, report]);
  const [anchor, setAnchor] = useState<TranscriptAnchor | null | undefined>(() => isSubagentRunning(agent) ? undefined : null);
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const [focused, setFocused] = useState<string>();
  const [sendError, setSendError] = useState('');
  const [sent, setSent] = useState<{text: string; afterSeq: number}>();
  const attempt = useRef<{id: string; text: string; kind: string} | undefined>(undefined);
  const posting = useRef(false);
  const lines = useMemo(() => renderTranscript(blocks, width, expanded, focused, history.logs),
    [blocks, width, expanded, focused, history.logs]);
  const partial = snapshot?.partial;
  const transcript = useMemo(() => partial?.text || partial?.reasoning
    ? lines.concat(renderLiveReply(agent.id, partial.text ?? '', partial.reasoning ?? '', width))
    : lines, [lines, agent.id, partial, width]);
  const detail = !isSubagentRunning(status) && status.detail;
  const legacyNotice = legacy ? '旧版记录 · 仅保留任务、状态及已返回的报告' : '';
  const pending = sent && !history.messages.some(message =>
    message.seq > sent.afterSeq && message.role === 'user' && message.text === sent.text);
  const note = clean(sendError || connection || (pending ? '已发送 · 等待子 Agent 接收' :
    [legacyNotice, detail ? details[detail] ?? detail : ''].filter(Boolean).join(' · ')));
  const showNote = rows >= 4 && Boolean(note);
  const footer = rows >= 3;
  const bodyRows = Math.max(0, rows - 1 - Number(showNote) - Number(footer));
  const composer = snapshot?.canSend ? Math.min(composerBoxRows(draft.text, width), Math.max(0, bodyRows - 1)) : 0;
  const height = bodyRows - composer;
  const top = anchor === null ? 0 : transcriptTop(transcript, height, anchor);

  function scroll(index: number) {
    const tail = Math.max(0, transcript.length - height);
    setFocused(undefined);
    setAnchor(index >= tail ? undefined : index <= 0 ? null : anchorAt(transcript, index));
  }
  function toggle(id: string) {
    setFocused(id);
    setAnchor(anchorAt(transcript, top));
    setExpanded(current => {
      const next = new Set(current);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  }

  async function send(input: string, kind = 'followup') {
    const text = input.trim();
    if (!text || !snapshot?.canSend || posting.current) return false;
    if (attempt.current?.text !== text || attempt.current.kind !== kind) {
      attempt.current = {id: randomUUID(), text, kind};
    }
    posting.current = true;
    setSendError('');
    try {
      await api(subagentPath(sessionId, agent.id) + '/inputs', 'POST',
        {submissionId: attempt.current.id, input: text, kind});
      attempt.current = undefined;
      setSent({text, afterSeq: history.messages.at(-1)?.seq ?? 0});
      setFocused(undefined);
      setAnchor(undefined);
      return true;
    } catch (e) {
      setSendError(clean(e instanceof Error ? e.message : String(e)));
      return false;
    } finally {
      posting.current = false;
    }
  }

  function handleKey(input: string, key: Key): boolean {
    if (key.escape) {
      if (focused && composer) setFocused(undefined);
      else close();
    }
    else if (key.ctrl && input === 'g' && composer) {
      void send(draft.text, 'steering').then(ok => {if (ok) changeDraft(emptyDraft);});
    }
    else if (key.upArrow || key.downArrow) scroll(top + (key.upArrow ? -1 : 1));
    else if (key.pageUp || key.pageDown) scroll(top + (key.pageUp ? -1 : 1) * Math.max(1, height - 1));
    else if ((key.home || key.end) && (!composer || !draft.text || focused)) {
      setFocused(undefined);
      setAnchor(key.home ? null : undefined);
    }
    else if (key.tab) {
      const current = transcript.findIndex(row => row.interactive && row.block === focused);
      const targets = transcript.flatMap((row, i) => row.interactive ? [i] : []);
      const index = key.shift
        ? targets.reverse().find(i => i < (current < 0 ? top + height : current))
        : targets.find(i => i >= (current < 0 ? top : current + 1));
      if (index === undefined) return true;
      setFocused(transcript[index].block);
      if (index < top || index >= top + height) setAnchor(anchorAt(transcript, index));
    } else if (key.return && (focused || !composer)) {
      const target = focused ?? transcript.slice(top, top + height).find(row => row.interactive)?.block;
      if (target) toggle(target);
    } else if (focused && input && !key.ctrl) {
      setFocused(undefined);
      return false;
    } else return false;
    return true;
  }
  useSafeInput(handleKey, {isActive: !composer});
  useMouse({
    onWheel: direction => scroll(top + (direction === 'up' ? -3 : 3)),
    onClick: click => {
      const row = click.row - (showNote ? 3 : 2);
      if (click.button !== 'left' || row < 0) return;
      if (row >= height) {
        if (row < height + composer) setFocused(undefined);
        return;
      }
      const target = blockAtViewportRow(transcript, top, row);
      if (target) toggle(target);
    },
  });

  const empty = clean(status.summary || status.task || (snapshot
    ? '这条子 Agent 记录仅包含状态。'
    : connection ? (showNote ? '' : connection) : '正在读取会话记录…'));
  return <Box height={rows} paddingX={1} flexDirection="column">
    <Text bold color={palette.accentBright} wrap="truncate-end">
      子 Agent [{clean(status.role)}] · {statusLabel(status)} · {clean(status.model)}
      {status.turn ? ` · 第 ${status.turn} 轮` : ''}
    </Text>
    {showNote && <Text color={palette.warning} wrap="truncate-end">{note.replace(/\s+/g, ' ')}</Text>}
    <Box height={height} flexDirection="column" overflow="hidden">
      {transcript.length === 0 && <Text color={palette.muted}>{empty}</Text>}
      {transcript.slice(top, top + height).map(row =>
        <Text key={row.block + ':' + row.line} wrap="truncate-end">{renderTranscriptLine(row, tick) || ' '}</Text>)}
    </Box>
    {composer > 0 && <Composer draft={draft} change={changeDraft} submit={send} shortcuts={handleKey}
      unsent="" menu={[]} menuIndex={0} onMenuIndex={() => {}} dismiss={() => {}}
      width={width} height={composer} startRow={2 + Number(showNote) + height}
      hasFooter={footer} menuRows={0} focused={!focused} placeholderText="向这个子 Agent 发送消息…"/>}
    {footer && <Text wrap="truncate-end" color={palette.muted}>
      {composer ? 'Enter 发送 · Ctrl+G 转向 · ' : ''}
      {top > 0 ? 'Home 开头 · ' : ''}{top + height < transcript.length ? 'End 最新 · ' : ''}
      ↑↓/PgUpDn 滚动 · Tab 选择 · Enter/点击 展开 · Esc 返回列表
    </Text>}
  </Box>;
}
