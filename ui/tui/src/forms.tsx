import React, {useState} from 'react';
import {Box, Text, useInput, type Key} from 'ink';
import stringWidth from 'string-width';
import {clean} from './api.js';
import {commands} from './commands.js';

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
  let first = Math.min(position,chars.length);
  let prefixWidth = 0;
  while (first > 0) {
    const step = stringWidth(glyph(chars[first-1]));
    if (prefixWidth+step > Math.floor(width/2)) break;
    first--;
    prefixWidth+=step;
  }
  const before = (first > 0 ? '…' : '') + chars.slice(first,position).map(glyph).join('');
  const cursor = chars[position] === undefined ? ' ' : glyph(chars[position]);
  let used = stringWidth(before)+stringWidth(cursor);
  let after = '';
  for (let i=position+1; i<chars.length; i++) {
    const ch = glyph(chars[i]);
    const size = stringWidth(ch);
    if (used+size>width) break;
    used+=size;
    after+=ch;
  }
  return <Text wrap="truncate-end">{before}<Text inverse>{cursor}</Text>{after}</Text>;
}

export type Draft = {text:string; position:number};
export const commandMenuLimit = 5;

export function Composer({submit, shortcuts, unsent, draft, change, menu, dismiss, width, focused}: {
  submit(input: string): Promise<boolean>;
  shortcuts(input: string, key: Key): boolean;
  unsent: string;
  draft: Draft;
  change(draft: Draft): void;
  menu: (typeof commands)[number][];
  dismiss(): void;
  width: number;
  focused: boolean;
}) {
  const [waiting, setWaiting] = useState(false);
  const [selected, setSelected] = useState(0);
  const {text:value,position} = draft;
  const index = Math.min(selected,Math.max(0,menu.length-1));
  const first = Math.max(0,index-commandMenuLimit+1);
  function update(text: string, caret: number) {
    change({text,position:caret});
    setSelected(0);
  }
  useInput((input, key) => {
    if (!waiting && focused && menu.length > 0) {
      if (key.escape) {dismiss();return;}
      if (key.upArrow || key.downArrow) {
        setSelected((index+(key.upArrow?-1:1)+menu.length)%menu.length);
        return;
      }
      if (key.tab) {
        const command=menu[index].name;
        update(command,command.length);
        return;
      }
    }
    if (shortcuts(input, key) || waiting) return;
    if (key.return) {
      if (key.meta) {
        const chars = Array.from(value);
        chars.splice(position, 0, '\n');
        update(chars.join(''),position+1);
        return;
      }
      if (!value.trim()) return;
      setWaiting(true);
      void submit(menu[index]?.name ?? value).then(ok => {
        if (ok) update('',0);
      }).finally(() => setWaiting(false));
      return;
    }
    if (key.upArrow && !value && unsent) {
      update(unsent,Array.from(unsent).length);
      return;
    }
    if (key.upArrow || key.downArrow || key.pageUp || key.pageDown || key.tab) return;
    const [next, caret] = edit(value, position, input, key);
    if (next !== value) update(next.slice(0,100_000),caret);
    else if (caret !== position) change({text:value,position:caret});
  });
  return <Box flexDirection="column">
    {menu.slice(first,first+commandMenuLimit).map((item,i)=>
      <Text key={item.name} wrap="truncate-end" color={first+i===index?'cyan':'gray'}>
        {first+i===index?'  ▸ ':'    '}{item.name}  <Text dimColor>{item.description}</Text>
      </Text>
    )}
    <Box height={3} borderStyle="round" borderColor={focused?'cyan':'gray'} paddingX={1}>
      <Text color={focused?'cyan':'gray'}>› </Text>
      <Cursor value={value} position={position} width={Math.max(1,width-6)}/>
    </Box>
  </Box>;
}

export function Form({title, fields, initial, save, close, extra, hint}: {
  title: string;
  fields: Field[];
  initial: Values;
  save(values: Values): Promise<void>;
  close(): void;
  extra?(key: string, values: Values): Promise<Values | void> | undefined;
  hint?: string;
}) {
  const [values, setValues] = useState(initial);
  const [selected, setSelected] = useState(0);
  const [position, setPosition] = useState(Array.from(initial[fields[0].name] ?? '').length);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState('');
  const field = fields[selected];
  const value = values[field.name] ?? '';
  useInput((input, key) => {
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
  return <Box flexDirection="column" paddingX={1}>
    <Text color="cyan" bold>{title}</Text>
    <Box flexDirection="column" borderStyle="round" borderColor="cyan" paddingX={1}>
      {fields.map((item, index) => <Box key={item.name}>
        <Text color={index === selected ? 'cyan' : 'gray'}>{index === selected ? '› ' : '  '}{item.label}  </Text>
        {index === selected
          ? <Cursor value={value} position={position} secret={item.secret}/>
          : <Text>{item.secret ? '•'.repeat(Math.min(15, (values[item.name] ?? '').length)) : clean(values[item.name] ?? '')}</Text>}
      </Box>)}
    </Box>
    <Text dimColor>{hint || '↑↓ 切换字段 · Ctrl+S 保存 · Esc 返回'}</Text>
    {working && <Text color="yellow">正在处理…</Text>}
    {error && <Text color="red">{error}</Text>}
  </Box>;
}
