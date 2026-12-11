import { useEffect, useRef, useState } from 'react';
import { Events } from '@wailsio/runtime';
import { Service } from '../bindings/github.com/pczx/telegram-downloader/internal/eventprobe';
import type { Payload } from '../bindings/github.com/pczx/telegram-downloader/internal/eventprobe';

/**
 * DevProbePanel —— Phase 2 运行时验证面板（临时工具，核心功能完成后移除）。
 *
 * 目的：证明「Go 后端 → React 前端」的事件推送在运行时真实可用。
 * 这里刻意用两条互相独立的证据链：
 *
 *   1. time 事件：后端定时器每秒主动推送，前端被动接收。
 *      —— 证明后端自发推送链路通畅，且前端订阅没有丢失事件。
 *   2. dev:probe 事件：用户点击按钮 → 前端调用后端 → 后端 Emit → 前端收到。
 *      —— 证明 IPC 调用与事件回推的完整闭环（含载荷数据）。
 *
 * 只有静态代码是证明不了这条链路的，必须真机跑一次。
 */

interface Counter {
  count: number;
  last: string;
}

const EMPTY: Counter = { count: 0, last: '—' };

export function DevProbePanel() {
  const [time, setTime] = useState<Counter>(EMPTY);
  const [probe, setProbe] = useState<Counter>(EMPTY);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  // 用 ref 记录首条事件到达时刻，便于用户口头确认"推送不是启动瞬间的假象"。
  const firstSeen = useRef<Record<string, number>>({});

  useEffect(() => {
    const offTime = Events.On('time', (e: any) => {
      const stamp = String(e?.data ?? '');
      firstSeen.current.time ??= Date.now();
      setTime((prev) => ({
        count: prev.count + 1,
        last: stamp.match(/\d{1,2}:\d{2}:\d{2}/)?.[0] ?? stamp,
      }));
    });

    const offProbe = Events.On('dev:probe', (e: any) => {
      const payload = e?.data as Payload | undefined;
      firstSeen.current.probe ??= Date.now();
      setProbe((prev) => ({
        count: prev.count + 1,
        last: payload ? `seq=${payload.seq} @ ${payload.time}` : '(空载荷)',
      }));
    });

    return () => {
      offTime?.();
      offProbe?.();
    };
  }, []);

  const sendProbe = async () => {
    setBusy(true);
    setError('');
    try {
      await Service.Emit();
    } catch (e: any) {
      setError(String(e?.message ?? e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="devprobe" aria-label="Phase 2 运行时验证">
      <header className="devprobe-head">
        <h2>Phase 2 运行时验证</h2>
        <span className="devprobe-tag">临时工具</span>
      </header>

      <div className="devprobe-row">
        <div className="devprobe-key">
          <span className={`probe-dot ${time.count > 0 ? "probe-dot-ok" : "probe-dot-wait"}`} />
          <code>time</code>
        </div>
        <div className="devprobe-val">
          <span>后端每秒主动推送</span>
          <strong>
            已接收 {time.count} 次 · 最后 {time.last}
          </strong>
        </div>
      </div>

      <div className="devprobe-row">
        <div className="devprobe-key">
          <span className={`probe-dot ${probe.count > 0 ? "probe-dot-ok" : "probe-dot-wait"}`} />
          <code>dev:probe</code>
        </div>
        <div className="devprobe-val">
          <span>点击按钮触发的按需推送</span>
          <strong>
            已接收 {probe.count} 次 · 最后 {probe.last}
          </strong>
        </div>
      </div>

      <div className="devprobe-actions">
        <button className="btn devprobe-btn" onClick={sendProbe} disabled={busy}>
          {busy ? '发送中…' : '发送测试事件'}
        </button>
        {error && <span className="devprobe-err">{error}</span>}
      </div>

      <p className="devprobe-hint">
        通过标准：<code>time</code> 计数持续增长 → 后端定时推送正常；
        点击按钮后 <code>dev:probe</code> 计数 +1 且 last 显示 seq → IPC 与事件回推正常。
      </p>
    </section>
  );
}
