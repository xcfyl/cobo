import {useEffect, useState} from 'react';
import {api, clean, stream, type Snapshot, type ToolOutput} from './api.js';
import {applyOpenLog, applySessionEvent, type OpenLog} from './sessionEvents.js';

export function useSessionStream(sessionId: string) {
  const [snapshot, setSnapshot] = useState<Snapshot>();
  const [connection, setConnection] = useState('');
  const [openLogs, setOpenLogs] = useState<ReadonlyMap<string, OpenLog>>(() => new Map());

  useEffect(() => {
    if (!sessionId) return;
    const stop = new AbortController();
    const id = sessionId;
    let retry: ReturnType<typeof setTimeout> | undefined;
    async function connect() {
      try {
        const initial = await api<Snapshot>('/sessions/' + id, 'GET', undefined, stop.signal);
        if (stop.signal.aborted) return;
        setOpenLogs(new Map());
        setSnapshot(initial);
        setConnection('');
        await stream(id, initial.after, stop.signal, event => {
          if (stop.signal.aborted) return;
          setSnapshot(current => current?.session.id === id ? applySessionEvent(current, event) : current);
          if (event.type === 'tool.output') {
            const output = event.data as ToolOutput;
            setOpenLogs(current => {
              const open = current.get(output.callId);
              return open ? new Map(current).set(output.callId, applyOpenLog(open, event.id, output)) : current;
            });
          }
        }, partial => {
          if (!stop.signal.aborted) setSnapshot(current => current?.session.id === id && partial.revision >= current.partial.revision
            ? {...current, partial} : current);
        });
      } catch (e) {
        if (!stop.signal.aborted) setConnection(clean(String((e as Error).message ?? e)));
      } finally {
        if (!stop.signal.aborted) retry = setTimeout(() => void connect(), 1000);
      }
    }
    void connect();
    return () => {
      stop.abort();
      clearTimeout(retry);
    };
  }, [sessionId]);

  return {snapshot, setSnapshot, connection, setConnection, openLogs, setOpenLogs};
}
