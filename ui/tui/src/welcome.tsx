import React from 'react';
import {Box, Text} from 'ink';
import {clean, type Profile, type Profiles} from './api.js';
import {palette} from './theme.js';
import {VERSION} from './version.js';
import {contextLabel, shortenPath} from './welcomeInfo.js';

const mark = [
  {text: '████ ████ █    ████', color: palette.brand},
  {text: '█    █  █ █    █  █', color: palette.accentBright},
  {text: '█    █  █ ████ █  █', color: palette.accent},
  {text: '████ ████ █  █ ████', color: palette.brandDeep},
] as const;

export function showMark(width: number) {
  return width >= 54;
}

export function welcomeRows(_width: number) {
  return 6;
}

export function Welcome({profile, providers, providersReady, workspace, width}: {
  profile?: Profile;
  providers?: Profiles;
  providersReady: boolean;
  workspace: string;
  width: number;
}) {
  const context = profile ? contextLabel(profile.context) : '';
  let summary: React.ReactNode;
  if (profile) {
    summary = <Text wrap="truncate-end">
      <Text color={palette.accentBright}>{clean(profile.model)}</Text>
      <Text color={palette.secondary}>{context ? '  [' + context + ']' : ''} · {clean(profile.name)}</Text>
    </Text>;
  } else if (!providersReady) {
    summary = <Text wrap="truncate-end" color={palette.muted}>正在读取模型配置…</Text>;
  } else if (!providers) {
    summary = <Text wrap="truncate-end" color={palette.danger}>无法读取模型配置 · 请确认 cobod 正在运行</Text>;
  } else if (providers.profiles.length === 0) {
    summary = <Text wrap="truncate-end" color={palette.warning}>未配置模型 · 输入 <Text color={palette.accent}>/setup</Text> 添加提供商</Text>;
  } else {
    summary = <Text wrap="truncate-end" color={palette.warning}>尚未选择模型 · 输入 <Text color={palette.accent}>/model</Text> 选择</Text>;
  }
  return <Box flexDirection="row" marginTop={1} marginBottom={1}>
    {showMark(width) && <Box flexDirection="column" flexShrink={0} marginRight={2}>
      {mark.map(row => <Text key={row.color} color={row.color}>{row.text}</Text>)}
    </Box>}
    <Box flexDirection="column" flexShrink={1}>
      <Text wrap="truncate-end">
        <Text bold color={palette.brand}>Cobo</Text>
        <Text color={palette.muted}> v{VERSION} · 本机编码工作台</Text>
      </Text>
      {summary}
      <Text color={palette.muted} wrap="truncate-end">{shortenPath(workspace)}</Text>
      <Text color={palette.muted} wrap="truncate-end">输入 <Text color={palette.secondary}>/</Text> 查看命令 · 点击思考或工具块可展开</Text>
    </Box>
  </Box>;
}
