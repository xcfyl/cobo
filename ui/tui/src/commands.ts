import type {ExtensionCommand} from './api.js';

export type SlashCommand = {readonly name: string; readonly description: string};

export const commands: readonly SlashCommand[] = [
  {name: '/model', description: '切换模型或添加提供商'},
  {name: '/setup', description: '配置模型提供商'},
  {name: '/mode', description: '切换执行模式（read-only / workspace-write / full-access）'},
  {name: '/policy', description: '配置禁用工具、审批规则与沙箱网络'},
  {name: '/undo', description: '回滚最近一轮或指定 Run 的文件改动'},
  {name: '/attach', description: '附带本地图片/截图进入上下文（/attach 路径）'},
  {name: '/fork', description: '从当前或指定消息序号分叉新会话（/fork [seq]）'},
  {name: '/steer', description: '运行中立即转向，跳过本轮剩余工具调用（/steer 指令）'},
  {name: '/worktree', description: '合并或清理当前 Git Worktree（/worktree merge|cleanup）'},
  {name: '/compact', description: '手动压缩当前会话上下文'},
  {name: '/logs', description: '浏览和展开会话里的工具结果'},
  {name: '/agents', description: '查看子 Agent 的运行状态与会话记录'},
  {name: '/diff', description: '查看工作区的 Git diff'},
  {name: '/sessions', description: '打开会话列表'},
  {name: '/mcp', description: '管理多 MCP 服务与健康状态'},
  {name: '/extensions', description: '查看已加载的本地扩展与自定义命令'},
] as const;

export function matchCommands(input: string, extra: readonly ExtensionCommand[] = []): SlashCommand[] {
  if (!/^\/[a-z0-9_-]*$/.test(input)) return [];
  const seen = new Set(commands.map(c => c.name));
  const merged: SlashCommand[] = [...commands];
  for (const cmd of extra) {
    if (!seen.has(cmd.name)) {
      seen.add(cmd.name);
      merged.push({name: cmd.name, description: `[扩展] ${cmd.description}`});
    }
  }
  return merged.filter(command => command.name.startsWith(input));
}

export function expandExtensionCommand(input: string, extra: readonly ExtensionCommand[] = []): string | undefined {
  const trimmed = input.trim();
  if (!trimmed.startsWith('/')) return undefined;
  const space = trimmed.indexOf(' ');
  const cmdName = space >= 0 ? trimmed.slice(0, space) : trimmed;
  const args = space >= 0 ? trimmed.slice(space + 1).trim() : '';
  const hit = extra.find(c => c.name === cmdName);
  if (!hit) return undefined;
  if (hit.prompt.includes('{{args}}')) {
    return hit.prompt.replaceAll('{{args}}', args);
  }
  return args ? `${hit.prompt}\n\n${args}` : hit.prompt;
}
