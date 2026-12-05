import assert from 'node:assert/strict';
import test from 'node:test';
import stripAnsi from 'strip-ansi';
import {applyOpenLog, applySessionEvent, hydrateOpenLog} from '../dist/sessionEvents.js';
import {buildTranscript, commandOutputLines, renderTranscript} from '../dist/transcript.js';

const command = {id:'call',name:'run_command',args:{program:'go',args:['test','./...']}};
const tool = {id:'call',name:'run_command',runId:'run',state:'running'};
const stdout = text => ({stream:'stdout',text});
const stderr = text => ({stream:'stderr',text});
const output = (id,chunks,truncated=false)=>({id,runId:'run',type:'tool.output',data:{callId:'call',chunks,truncated}});
const initial = {session:{id:'s'},messages:[],runs:[],tools:[],after:0,partial:{revision:1,runId:'run',text:'正在测试'}};

test('session events update the tool that owns the output and ignore duplicate cursors',()=>{
  let snapshot=applySessionEvent(initial,{id:1,runId:'run',type:'message.added',data:{seq:1,role:'assistant',text:'',calls:[command]}});
  assert.equal(snapshot.partial.text,undefined);
  snapshot=applySessionEvent(snapshot,{id:2,runId:'run',type:'tool.started',data:tool});
  const event=output(3,[stdout('a'.repeat(4096)),stderr('失败\n')],true);
  snapshot=applySessionEvent(snapshot,event);
  assert.equal(snapshot.tools[0].preview.at(-1).text,'失败\n');
  assert.equal(snapshot.tools[0].outputTruncated,true);
  assert.equal(snapshot.tools[0].preview.map(batch=>Buffer.byteLength(batch.text)).reduce((a,b)=>a+b),4096);
  assert.strictEqual(applySessionEvent(snapshot,event),snapshot);
  const finished={...snapshot.tools[0],state:'failed',execution:{exitCode:7,durationMs:412,outcome:'exited',truncated:true}};
  snapshot=applySessionEvent(snapshot,{id:4,type:'tool.finished',data:finished});
  const view=renderTranscript(buildTranscript(snapshot.messages,snapshot.tools),120,new Set(),undefined).map(row=>stripAnsi(row.text)).join('\n');
  assert.match(view,/退出码 7/);
  assert.match(view,/412ms/);
  assert.match(view,/输出已截断/);
  assert.match(view,/stderr 失败/);
});

test('opening an active log merges output arriving during fetch with no duplicates',()=>{
  const request=Symbol();
  let view={state:'loading',request,pending:[]};
  view=applyOpenLog(view,3,output(3,[stdout('first\n')]).data);
  view=applyOpenLog(view,4,output(4,[stderr('second\n')]).data);
  const old={after:3,chunks:[stdout('first\n')],truncated:false};
  view=hydrateOpenLog(view,request,old);
  view=applyOpenLog(view,4,output(4,[stderr('second\n')]).data);
  assert.deepEqual(view,{state:'ready',log:{after:4,chunks:[stdout('first\n'),stderr('second\n')],truncated:false}});
});

test('stream chunk splits preserve command lines and channel labels',()=>{
  assert.deepEqual(commandOutputLines([stdout('st'),stderr('warning\n'),stdout('art\nend')]),[
    stdout('start'),stderr('warning'),stdout('end'),
  ]);
});
