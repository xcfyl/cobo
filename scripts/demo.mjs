import {execFileSync, spawn} from 'node:child_process';
import {once} from 'node:events';
import {mkdir, mkdtemp, readFile, rm, writeFile} from 'node:fs/promises';
import {createServer} from 'node:http';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {createInterface} from 'node:readline';
import {setTimeout as delay} from 'node:timers/promises';
import {fileURLToPath} from 'node:url';

const project = fileURLToPath(new URL('../', import.meta.url));
const moduleName = 'example.org/calculator-demo';
const testArgs = {program: 'go', args: ['test', './...']};
const resume = Promise.withResolvers();
const stop = Promise.withResolvers();
let waitingForResume = false;

async function createWorkspace(dir) {
  await mkdir(dir);
  await Promise.all([
    writeFile(join(dir, 'go.mod'), 'module ' + moduleName + '\n\ngo 1.25.0\n'),
    writeFile(join(dir, 'calculator.go'), 'package calculator\n\nfunc Add(a, b int) int {\n\treturn a - b\n}\n'),
    writeFile(join(dir, 'calculator_test.go'), `package calculator

import "testing"

func TestAdd(t *testing.T) {
	if got := Add(2, 3); got != 5 {
		t.Fatalf("Add(2, 3) = %d, want 5", got)
	}
}
`),
  ]);
  const gitEnv = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('GIT_')));
  const git = (...args) => execFileSync('git', [
    '-c', 'user.name=Cobo Demo', '-c', 'user.email=demo@example.invalid', ...args,
  ], {
    cwd: dir, stdio: 'inherit',
    env: {...gitEnv, GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null'},
  });
  git('init', '--quiet', '--template=');
  git('add', '--', 'go.mod', 'calculator.go', 'calculator_test.go');
  git('commit', '--quiet', '--no-gpg-sign', '-m', 'Seed failing addition test');
}

function delta(response, content, finishReason = null) {
  response.write('data: ' + JSON.stringify({
    choices: [{index: 0, delta: content, finish_reason: finishReason}],
  }) + '\n\n');
}

async function serveModel(request, response) {
  if (request.method !== 'POST' || request.url !== '/chat/completions') {
    response.writeHead(404).end();
    return;
  }
  const chunks = [];
  for await (const chunk of request) chunks.push(chunk);
  const {messages} = JSON.parse(Buffer.concat(chunks));
  const results = messages.filter(message => message.role === 'tool').map(message => message.content);
  const say = text => delta(response, {content: text});
  const call = (name, args) => delta(response, {
    tool_calls: [{
      index: 0, id: 'demo-' + results.length, type: 'function',
      function: {name, arguments: JSON.stringify(args)},
    }],
  }, 'tool_calls');
  response.writeHead(200, {'Content-Type': 'text/event-stream; charset=utf-8'});

  if (results.length === 0) {
    say('我先运行测试，确认加法出了什么问题。');
    call('run_command', testArgs);
  } else if (results.length === 1 && results[0].includes('Add(2, 3) = -1, want 5')) {
    say('测试复现了错误。我再读取加法的实现。');
    call('read_file', {path: 'calculator.go'});
  } else if (results.length === 2 && results[1].includes('return a - b')) {
    waitingForResume = true;
    console.log('\n已复现失败。请重开 TUI 并打开 calculator-demo，再回到此终端按 Enter 继续。');
    say('实现用了减法。现在可以关闭 TUI，再打开 calculator-demo 会话。');
    await resume.promise;
    call('edit_file', {path: 'calculator.go', old: 'return a - b', new: 'return a + b'});
  } else if (results.length === 3 && results[2].includes('Updated calculator.go')) {
    call('run_command', testArgs);
  } else if (results.length === 4 && results[3].split('\n').some(line => {
    const [status, testedModule] = line.split(/\s+/);
    return status === 'ok' && testedModule === moduleName;
  })) {
    delta(response, {content: '测试通过。已把减法改成加法，输入 /diff 可以查看改动。'}, 'stop');
  } else {
    delta(response, {content: '结果和演示预期不符，请展开对应的工具记录查看测试输出。'}, 'stop');
  }
  response.end('data: [DONE]\n\n');
}

function shellQuote(value) {
  return "'" + value.replaceAll("'", "'\\''") + "'";
}

async function waitForEndpoint(dir, daemon) {
  const deadline = Date.now() + 10_000;
  while (Date.now() < deadline && daemon.exitCode === null && daemon.signalCode === null) {
    try {
      return JSON.parse(await readFile(join(dir, 'endpoint.json'), 'utf8'));
    } catch (error) {
      if (error.code !== 'ENOENT') throw error;
    }
    await delay(50);
  }
  throw new Error('演示后台未能启动。');
}

async function configureModel(endpoint, modelURL) {
  async function put(route, data) {
    const response = await fetch(endpoint.url + '/v1' + route, {
      method: 'PUT',
      headers: {'Authorization': 'Bearer ' + endpoint.token, 'Content-Type': 'application/json'},
      body: JSON.stringify(data),
      signal: AbortSignal.timeout(5_000),
    });
    if (!response.ok) throw new Error('无法配置演示模型，HTTP ' + response.status);
    return response.json();
  }
  const profile = await put('/providers', {
    profile: {name: 'Cobo Demo', protocol: 'chat-completions', url: modelURL, model: 'calculator-fixture'},
  });
  await put('/providers/default', {profileId: profile.id});
}

const root = await mkdtemp(join(tmpdir(), 'cobo-demo-'));
const workspace = join(root, 'calculator-demo');
const data = join(root, 'data');
let daemon;
let daemonExit;
let input;
const signals = ['SIGINT', 'SIGTERM', 'SIGHUP'];
const server = createServer((request, response) => {
  void serveModel(request, response).catch(() => {
    if (!response.headersSent) response.writeHead(400);
    response.end();
  });
});

try {
  for (const signal of signals) process.once(signal, stop.resolve);
  await createWorkspace(workspace);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  daemon = spawn(join(project, 'build/cobod'), ['-data', data], {
    cwd: workspace, stdio: ['ignore', 'ignore', 'inherit'],
  });
  daemonExit = once(daemon, 'exit');
  const unexpectedExit = daemonExit.then(() => { throw new Error('演示后台已退出。'); });
  const endpoint = await Promise.race([
    waitForEndpoint(data, daemon),
    unexpectedExit,
  ]);
  await configureModel(endpoint, 'http://127.0.0.1:' + server.address().port);

  console.log('\n在另一个终端运行下面这条命令。关闭该终端后也用同一条命令接回会话。\n');
  console.log('cd ' + shellQuote(workspace) + ' && COBO_HOME=' + shellQuote(data) + ' ' + shellQuote(join(project, 'scripts/cobo')));
  console.log('\n在 TUI 输入「修复加法函数并运行测试」。结束演示时在此终端按 Ctrl+C。');
  input = createInterface({input: process.stdin, output: process.stdout});
  input.on('line', () => {
    if (!waitingForResume) return;
    waitingForResume = false;
    resume.resolve();
  });
  input.once('close', stop.resolve);
  await Promise.race([stop.promise, unexpectedExit]);
} catch (error) {
  console.error('Cobo 演示失败 · ' + error.message);
  process.exitCode = 1;
} finally {
  input?.close();
  server.close();
  server.closeAllConnections();
  resume.resolve();
  if (daemon?.pid && daemon.exitCode === null && daemon.signalCode === null) {
    daemon.kill('SIGTERM');
    const deadline = setTimeout(() => daemon.kill('SIGKILL'), 12_000);
    try {
      await daemonExit;
    } finally {
      clearTimeout(deadline);
    }
  }
  try {
    await rm(root, {recursive: true, force: true});
  } finally {
    for (const signal of signals) process.removeListener(signal, stop.resolve);
  }
}
