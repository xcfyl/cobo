export const commands = [
  {name: '/model', description: '切换模型或添加提供商'},
  {name: '/setup', description: '配置模型提供商'},
  {name: '/compact', description: '手动压缩当前会话上下文'},
  {name: '/logs', description: '浏览和展开会话里的工具结果'},
  {name: '/diff', description: '查看工作区的 Git diff'},
  {name: '/sessions', description: '打开会话列表'},
  {name: '/mcp', description: '配置本地 MCP 服务'},
] as const;

export function matchCommands(input: string) {
  if (!/^\/[a-z-]*$/.test(input)) return [];
  return commands.filter(command => command.name.startsWith(input));
}
