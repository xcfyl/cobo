import React, {useState} from 'react';
import {Box, Text, useCursor, type Key} from 'ink';
import stringWidth from 'string-width';
import {clean} from './api.js';
import {commands} from './commands.js';
import {menuWindowStart} from './conversationLayout.js';
import {useSafeInput} from './mouse.js';
import {palette} from './theme.js';

export type Field = {label: string; name: string; secret?: boolean};
type Values = Record<string, string>;

function edit(value: string, position: number, input: string, key: Key): [string, number] {
  const chars = Array.from(value);
  if (key.leftArrow) return [value, Math.max(0, position - 1)];
  if (key.rightArrow) return [value, Math.min(chars.length, position + 1)];
  if (key.home) return [value, 0];
  if (key.end) return [value, chars.length];
  if (key.backspace || key.delete) {
    if (position === 0) return [value, 0];
    chars.splice(position - 1, 1);
    return [chars.join(''), position - 1];
  }
  if (!key.ctrl && !key.meta && input) {
    const added = Array.from(clean(input).replace(/\r/g, '\n'));
    chars.splice(position, 0, ...added);
    return [chars.join(''), position + added.length];
  }
  return [value, position];
}

function Cursor({value, position, secret, width = 80}: {value: string; position: number; secret?: boolean; width?: number}) {
  const chars = Array.from(value);
  const glyph = (c: string) => secret ? '•' : c === '\n' ? '↵' : c === '\t' ? '⇥' : c;
  let first = Math.min(position, chars.length);
  let prefixWidth = 0;
  while (first > 0) {
    const step = stringWidth(glyph(chars[first - 1]));
    if (prefixWidth + step > Math.floor(width / 2)) break;
    first--;
    prefixWidth += step;
  }
  const before = (first > 0 ? '…' : '') + chars.slice(first, position).map(glyph).join('');
  const cursor = chars[position] === undefined ? ' ' : glyph(chars[position]);
  let used = stringWidth(before) + stringWidth(cursor);
  let after = '';
  for (let i = position + 1; i < chars.length; i++) {
    const ch = glyph(chars[i]);
    const size = stringWidth(ch);
    if (used + size > width) break;
    used += size;
    after += ch;
  }
  return <Text wrap="truncate-end">{before}<Text inverse>{cursor}</Text>{after}</Text>;
}

type VisualRow = {
  before: string;
  cursor?: string;
  after: string;
  hasCursor: boolean;
};

const maxComposerLines = 4;

export function layoutComposer(value: string, position: number, innerWidth: number, maxLines = maxComposerLines): {rows: VisualRow[]; totalRows: number} {
  const safeWidth = Math.max(2, innerWidth);
  const chars = Array.from(value);
  const clampedPos = Math.max(0, Math.min(chars.length, position));

  type Segment = {start: number; end: number; hasTrailingCursorSlot: boolean};
  const segments: Segment[] = [];
  let index = 0;
  while (index <= chars.length) {
    const lineStart = index;
    let widthUsed = 0;
    let brokenByWidth = false;
    while (index < chars.length) {
      const ch = chars[index];
      if (ch === '\n') {
        segments.push({start: lineStart, end: index, hasTrailingCursorSlot: true});
        index++;
        brokenByWidth = true;
        break;
      }
      const display = ch === '\t' ? '  ' : ch;
      const w = stringWidth(display);
      if (widthUsed > 0 && widthUsed + w > safeWidth - 1) {
        segments.push({start: lineStart, end: index, hasTrailingCursorSlot: false});
        brokenByWidth = true;
        break;
      }
      widthUsed += w;
      index++;
    }
    if (!brokenByWidth) {
      segments.push({start: lineStart, end: index, hasTrailingCursorSlot: true});
      break;
    }
  }

  let cursorRow = segments.length - 1;
  for (let r = 0; r < segments.length; r++) {
    const seg = segments[r];
    if (clampedPos >= seg.start && (clampedPos < seg.end || (clampedPos === seg.end && seg.hasTrailingCursorSlot))) {
      cursorRow = r;
      break;
    }
  }

  const windowStart = Math.max(0, Math.min(cursorRow - maxLines + 1, segments.length - maxLines));
  const visible = segments.slice(windowStart, windowStart + maxLines);

  const glyph = (c: string) => c === '\t' ? '  ' : c;
  const rows: VisualRow[] = visible.map((seg, i) => {
    const rowIdx = windowStart + i;
    const isCursorRow = rowIdx === cursorRow;
    if (!isCursorRow) {
      return {
        before: chars.slice(seg.start, seg.end).map(glyph).join(''),
        after: '',
        hasCursor: false,
      };
    }
    const before = chars.slice(seg.start, clampedPos).map(glyph).join('');
    const cursor = clampedPos < seg.end ? glyph(chars[clampedPos]) : ' ';
    const after = clampedPos < seg.end ? chars.slice(clampedPos + 1, seg.end).map(glyph).join('') : '';
    return {before, cursor, after, hasCursor: true};
  });

  return {rows, totalRows: segments.length};
}

export function composerContentRows(text: string, width: number): number {
  const innerWidth = Math.max(2, width - 6);
  return Math.min(maxComposerLines, Math.max(1, layoutComposer(text, Array.from(text).length, innerWidth).totalRows));
}

export function composerBoxRows(text: string, width: number): number {
  return 2 + composerContentRows(text, width);
}

export type Draft = {text: string; position: number};
export const commandMenuLimit = 5;

const composerPrompt = '› ';

export function composerCursorPosition(rows: VisualRow[], startRow: number, height: number, hasFooter: boolean) {
  const line = rows.findIndex(row => row.hasCursor);
  if (line < 0) return undefined;

  const bordered = height >= 3;
  const last = rows.at(-1)!;
  const lastRowHasText = rows.length === height &&
    (rows.length === 1 || Boolean((last.before + (last.cursor ?? '') + last.after).trimEnd()));
  // Ink 6.8 moves one line too far up when a fullscreen frame has no trailing newline.
  const inkRowAdjustment = hasFooter || bordered || lastRowHasText ? 1 : 0;
  return {
    x: 1 + (bordered ? 2 : 0) + stringWidth(composerPrompt + rows[line].before),
    y: startRow - 1 + (bordered ? 1 : 0) + line + inkRowAdjustment,
  };
}

export function Composer({
  submit, shortcuts, unsent, draft, change, menu, menuIndex, onMenuIndex, dismiss,
  fileMenu = [], fileMenuIndex = 0, onFileMenuIndex, onPickFile, dismissFileMenu,
  width, height, startRow, hasFooter, menuRows, focused,
  placeholderText = '输入任务，@ 引用文件或图片，/ 查看命令…',
}: {
  submit(input: string): Promise<boolean>;
  shortcuts(input: string, key: Key): boolean;
  unsent: string;
  draft: Draft;
  change(draft: Draft): void;
  menu: (typeof commands)[number][];
  menuIndex: number;
  onMenuIndex(index: number): void;
  dismiss(): void;
  fileMenu?: string[];
  fileMenuIndex?: number;
  onFileMenuIndex?(index: number): void;
  onPickFile?(path: string): void;
  dismissFileMenu?(): void;
  width: number;
  height: number;
  startRow: number;
  hasFooter: boolean;
  menuRows: number;
  focused: boolean;
  placeholderText?: string;
}) {
  const [waiting, setWaiting] = useState(false);
  const {setCursorPosition} = useCursor();
  const {text: value, position} = draft;
  const index = Math.min(menuIndex, Math.max(0, menu.length - 1));
  const first = menuWindowStart(index, menuRows);
  const fileIndex = Math.min(fileMenuIndex, Math.max(0, fileMenu.length - 1));
  const fileFirst = menuWindowStart(fileIndex, menuRows);
  function update(text: string, caret: number) {
    change({text, position: caret});
    onMenuIndex(0);
    onFileMenuIndex?.(0);
  }
  useSafeInput((input, key) => {
    if (!waiting && focused && menu.length > 0) {
      if (key.escape) {dismiss(); return;}
      if (key.upArrow || key.downArrow) {
        onMenuIndex((index + (key.upArrow ? -1 : 1) + menu.length) % menu.length);
        return;
      }
      if (key.tab) {
        const command = menu[index].name;
        update(command, command.length);
        return;
      }
    }
    if (!waiting && focused && menu.length === 0 && fileMenu.length > 0) {
      if (key.escape) {dismissFileMenu?.(); return;}
      if (key.upArrow || key.downArrow) {
        onFileMenuIndex?.((fileIndex + (key.upArrow ? -1 : 1) + fileMenu.length) % fileMenu.length);
        return;
      }
      if (key.tab || (key.return && !key.meta)) {
        onPickFile?.(fileMenu[fileIndex]);
        return;
      }
    }
    // 翻页键和 Shift+Tab 永远先交给外层（输入框不使用它们）。
    if (key.pageUp || key.pageDown || (key.shift && key.tab)) {shortcuts(input, key); return;}
    if (shortcuts(input, key) || waiting) return;
    if (key.return) {
      if (key.meta) {
        const chars = Array.from(value);
        chars.splice(position, 0, '\n');
        update(chars.join(''), position + 1);
        return;
      }
      if (!value.trim()) return;
      setWaiting(true);
      void submit(menu[index]?.name ?? value).then(ok => {
        if (ok) update('', 0);
      }).finally(() => setWaiting(false));
      return;
    }
    // 方向键只在输入框确实用得上时才拦截，其余情况上交给外层（浏览记录 / 取回未发送消息）。
    if (key.upArrow || key.downArrow || key.tab) {
      if (key.upArrow && !value && unsent) {
        update(unsent, Array.from(unsent).length);
        return;
      }
      if (shortcuts(input, key)) return;
      if (waiting) return;
    }
    const [next, caret] = edit(value, position, input, key);
    if (next !== value) update(next.slice(0, 100_000), caret);
    else if (caret !== position) change({text: value, position: caret});
  });

  const bordered = height >= 3;
  const rows = height > 0
    ? layoutComposer(value, position, width - (bordered ? 6 : 2), height - (bordered ? 2 : 0)).rows
    : [];
  setCursorPosition(focused ? composerCursorPosition(rows, startRow, height, hasFooter) : undefined);
  if (height === 0) return null;
  const borderColor = focused ? palette.accent : palette.divider;
  const promptColor = focused ? palette.accentBright : palette.muted;
  const placeholder = !value && focused;

  return <Box flexDirection="column" flexShrink={0}>
    {menu.slice(first, first + menuRows).map((item, i) => {
      const active = first + i === index;
      return <Text key={item.name} wrap="truncate-end" color={active ? palette.accentBright : palette.secondary}>
        {active ? '  ▸ ' : '    '}{item.name.padEnd(11)}<Text color={palette.muted}>{item.description}</Text>
      </Text>;
    })}
    {menu.length === 0 && fileMenu.slice(fileFirst, fileFirst + menuRows).map((file, i) => {
      const active = fileFirst + i === fileIndex;
      return <Text key={file} wrap="truncate-end" color={active ? palette.accentBright : palette.secondary}>
        {active ? '  ▸ ' : '    '}@{clean(file)}
      </Text>;
    })}
    <Box flexDirection="column" height={height} borderStyle={bordered ? 'round' : undefined}
      borderColor={borderColor} paddingX={bordered ? 1 : 0}>
      {rows.map((row, idx) => <Box key={idx}>
        <Text color={promptColor}>{idx === 0 ? composerPrompt : '  '}</Text>
        {row.hasCursor
          ? <Text wrap="truncate-end">
              {row.before}
              {row.cursor}
              {row.after}
              {placeholder && <Text color={palette.muted}>{placeholderText}</Text>}
            </Text>
          : <Text wrap="truncate-end">{row.before || ' '}</Text>}
      </Box>)}
    </Box>
  </Box>;
}

export function Form({title, fields, initial, save, close, extra, hint, rows: height}: {
  title: string;
  fields: Field[];
  initial: Values;
  save(values: Values): Promise<void>;
  close(): void;
  extra?(key: string, values: Values): Promise<Values | void> | undefined;
  hint?: string;
  rows?: number;
}) {
  const [values, setValues] = useState(initial);
  const [selected, setSelected] = useState(0);
  const [position, setPosition] = useState(Array.from(initial[fields[0].name] ?? '').length);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState('');
  const field = fields[selected];
  const value = values[field.name] ?? '';
  useSafeInput((input, key) => {
    if (key.escape) {if (!working) close(); return;}
    if (working) return;
    const send = (key.ctrl && input === 's') || (key.return && selected === fields.length - 1);
    if (send) {
      setError(''); setWorking(true);
      void save(values).catch(e => setError(clean(String(e.message ?? e)))).finally(() => setWorking(false));
      return;
    }
    if (key.ctrl && extra) {
      const result = extra(input, values);
      if (result) {
        setError(''); setWorking(true);
        void result.then(next => {
          if (next) {
            setValues(next);
            setPosition(Array.from(next[field.name] ?? '').length);
          }
        }).catch(e => setError(clean(String(e.message ?? e)))).finally(() => setWorking(false));
        return;
      }
    }
    if (key.return || key.tab || key.downArrow || key.upArrow) {
      const step = key.upArrow || key.shift ? -1 : 1;
      const index = (selected + step + fields.length) % fields.length;
      setSelected(index); setPosition(Array.from(values[fields[index].name] ?? '').length);
      return;
    }
    const [next, caret] = edit(value, position, input, key);
    setValues({...values, [field.name]: next.slice(0, 4000)});
    setPosition(caret);
  });
  return <Box flexDirection="column" height={height} paddingX={1}>
    <Text color={palette.accentBright} bold>{title}</Text>
    <Box flexDirection="column" borderStyle="round" borderColor={palette.accent} paddingX={1}>
      {fields.map((item, index) => <Box key={item.name}>
        <Text color={index === selected ? palette.accentBright : palette.secondary}>{index === selected ? '› ' : '  '}{item.label}  </Text>
        {index === selected
          ? <Cursor value={value} position={position} secret={item.secret}/>
          : <Text color={palette.secondary}>{item.secret ? '•'.repeat(Math.min(15, (values[item.name] ?? '').length)) : clean(values[item.name] ?? '')}</Text>}
      </Box>)}
    </Box>
    <Text color={palette.muted}>{hint || '↑↓ 切换字段 · Ctrl+S 保存 · Esc 返回'}</Text>
    {working && <Text color={palette.warning}>正在处理…</Text>}
    {error && <Text color={palette.danger}>{error}</Text>}
  </Box>;
}
