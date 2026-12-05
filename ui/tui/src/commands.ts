export const commands = [
  {name: '/model', description: '切换模型或添加提供商'},
  {name: '/setup', description: '配置模型提供商'},
  {name: '/mode', description: '切换执行模式（read-only / workspace-write / full-access）'},
  {name: '/policy', description: '配置禁用工具、审批规则与沙箱网络'},
  {name: '/undo', description: '回滚最近一轮或指定 Run 的文件改动'},
  {name: '/attach', description: '附带本地图片/截图进入上下文（/attach 路径）'},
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
