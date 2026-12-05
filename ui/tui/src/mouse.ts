import {useEffect, useRef} from 'react';
import {useInput, useStdin, type Key} from 'ink';

export type MouseButton = 'left' | 'middle' | 'right' | 'wheelUp' | 'wheelDown' | 'other';

export type MouseEvent = {
  kind: 'press' | 'release' | 'wheel';
  button: MouseButton;
  col: number;
  row: number;
  shift: boolean;
  meta: boolean;
  ctrl: boolean;
};

const sgrMousePattern = /^\x1b\[<(\d+);(\d+);(\d+)([Mm])$/;
const strippedMousePattern = /^\[<\d+;\d+;\d+[Mm]$/;

export function isMouseInput(input: string): boolean {
  return sgrMousePattern.test(input) || strippedMousePattern.test(input);
}

export function parseMouseEvent(raw: string): MouseEvent | undefined {
  const match = sgrMousePattern.exec(raw);
  if (!match) return undefined;
  const code = Number(match[1]);
  const col = Number(match[2]);
  const row = Number(match[3]);
  const action = match[4];
  if (!Number.isFinite(code) || !Number.isFinite(col) || !Number.isFinite(row)) return undefined;

  const shift = (code & 4) !== 0;
  const meta = (code & 8) !== 0;
  const ctrl = (code & 16) !== 0;
  const isWheel = (code & 64) !== 0;
  const isMotion = (code & 32) !== 0;
  const low = code & 3;

  if (isWheel) {
    return {
      kind: 'wheel',
      button: low === 0 ? 'wheelUp' : low === 1 ? 'wheelDown' : 'other',
      col,
      row,
      shift,
      meta,
      ctrl,
    };
  }
  if (isMotion) return undefined;

  const button: MouseButton = low === 0 ? 'left' : low === 1 ? 'middle' : low === 2 ? 'right' : 'other';
  return {
    kind: action === 'M' ? 'press' : 'release',
    button,
    col,
    row,
    shift,
    meta,
    ctrl,
  };
}

export function isClickWithinTolerance(
  down: {col: number; row: number} | undefined,
  up: {col: number; row: number},
): boolean {
  if (!down) return false;
  return Math.abs(down.col - up.col) <= 1 && Math.abs(down.row - up.row) <= 1;
}

export function enableMouseTracking(stream: NodeJS.WriteStream = process.stdout): () => void {
  if (!stream.isTTY) return () => {};
  const enable = '\x1b[?1000h\x1b[?1006h';
  const disable = '\x1b[?1000l\x1b[?1006l';
  stream.write(enable);
  let active = true;
  const cleanup = () => {
    if (!active) return;
    active = false;
    try {
      if (!stream.destroyed && stream.writable) stream.write(disable);
    } catch {
      // Best-effort cleanup on shutdown.
    }
  };
  process.once('exit', cleanup);
  return () => {
    process.off('exit', cleanup);
    cleanup();
  };
}

export function useSafeInput(
  handler: (input: string, key: Key) => void,
  options?: {isActive?: boolean},
) {
  useInput((input, key) => {
    if (isMouseInput(input)) return;
    handler(input, key);
  }, options);
}

export type MouseClick = {col: number; row: number; button: MouseButton; shift: boolean; meta: boolean; ctrl: boolean};

export function useMouse(
  callbacks: {
    onClick?: (event: MouseClick) => void;
    onWheel?: (direction: 'up' | 'down', col: number, row: number) => void;
  },
  isActive = true,
) {
  const {internal_eventEmitter} = useStdin();
  const downRef = useRef<{col: number; row: number; button: MouseButton} | undefined>(undefined);
  const cbRef = useRef(callbacks);
  cbRef.current = callbacks;

  useEffect(() => {
    if (!isActive || !internal_eventEmitter) return;
    const onInput = (raw: string) => {
      const event = parseMouseEvent(raw);
      if (!event) return;
      if (event.kind === 'wheel') {
        if (event.button === 'wheelUp') cbRef.current.onWheel?.('up', event.col, event.row);
        else if (event.button === 'wheelDown') cbRef.current.onWheel?.('down', event.col, event.row);
        return;
      }
      if (event.kind === 'press') {
        downRef.current = {col: event.col, row: event.row, button: event.button};
        return;
      }
      if (event.kind === 'release') {
        const down = downRef.current;
        downRef.current = undefined;
        if (down && down.button === event.button && isClickWithinTolerance(down, event)) {
          cbRef.current.onClick?.({
            col: event.col,
            row: event.row,
            button: event.button,
            shift: event.shift,
            meta: event.meta,
            ctrl: event.ctrl,
          });
        }
      }
    };
    internal_eventEmitter.on('input', onInput);
    return () => {
      internal_eventEmitter.removeListener('input', onInput);
    };
  }, [isActive, internal_eventEmitter]);
}
