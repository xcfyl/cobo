import type {Profile} from './api.js';

export const blankProvider: Profile = {
  id: '', name: '', protocol: 'chat-completions', url: '', model: '',
  context: 32768, output: 2048, hasKey: false,
};

function preset(name: string, protocol: string, url: string, model: string): Profile {
  return {...blankProvider, name, protocol, url, model, context: 65536, output: 4096};
}

export const providerPresets = [
  preset('DeepSeek', 'chat-completions', 'https://api.deepseek.com', 'deepseek-flash'),
  preset('MiniMax（中国站）', 'anthropic', 'https://api.minimax.cn/anthropic', 'MiniMax-M3'),
  preset('MiniMax（国际站）', 'anthropic', 'https://api.minimax.io/anthropic', 'MiniMax-M3'),
];
