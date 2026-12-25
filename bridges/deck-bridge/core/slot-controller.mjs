import { randomBytes } from 'node:crypto';
import { renderPairingSvgDataUri, renderSlotSvgDataUri, renderStatusSvgDataUri } from './keycap-svg.mjs';

function newOperationId() {
  return randomBytes(16).toString('hex');
}

/**
 * Coordinates the bidirectional bridge between Ulanzi Studio / Elgato Stream Deck /
 * OpenDeck host events and Aboard Host's Managed Slots protocol (aboard.deck-bridge/1).
 */
export class DeckSlotController {
  constructor({ sendToHost, sendToAboard, keycapSize = 196, debounceMs = 250 }) {
    this.sendToHost = sendToHost;
    this.sendToAboard = sendToAboard;
    this.keycapSize = keycapSize;
    this.debounceMs = debounceMs;
    // contextId -> { slotKey, mode }
    this.contexts = new Map();
    this.lastSurface = null;
    this.pendingVerifyCode = null;
    this.lastPressAt = new Map();
    this.pendingOps = new Map(); // operationId -> contextId
  }

  declaredSlotKeys() {
    const keys = [];
    for (const meta of this.contexts.values()) {
      if (meta.slotKey) keys.push(meta.slotKey);
    }
    return [...new Set(keys)].sort();
  }

  handleHostMessage(msg) {
    if (!msg || typeof msg !== 'object') return;
    const ctx = msg.context;
    const settings = msg.payload?.settings ?? {};

    switch (msg.event) {
      case 'willAppear':
      case 'didReceiveSettings': {
        const slotKey = this.resolveSlotKey(msg.action, settings, ctx);
        const mode = settings.mode || (String(msg.action || '').endsWith('.context') ? 'context_indicator' : 'managed_slot');
        this.contexts.set(ctx, { slotKey, mode });
        this.renderContext(ctx);
        this.sendToAboard({ type: 'slots.declare', declaredSlots: this.declaredSlotKeys() });
        break;
      }
      case 'willDisappear': {
        this.contexts.delete(ctx);
        this.sendToAboard({ type: 'slots.declare', declaredSlots: this.declaredSlotKeys() });
        break;
      }
      case 'keyDown':
      case 'dialDown':
      case 'dialRotate': {
        const meta = this.contexts.get(ctx);
        if (!meta?.slotKey) return;
        const now = Date.now();
        const prev = this.lastPressAt.get(ctx) ?? 0;
        if (msg.event !== 'dialRotate' && now - prev < this.debounceMs) {
          return;
        }
        this.lastPressAt.set(ctx, now);

        const renderedSlot = this.lastSurface?.slots?.find(s => s.slotKey === meta.slotKey);
        const operationId = newOperationId();
        this.pendingOps.set(operationId, ctx);
        const triggerEvent = msg.event === 'dialRotate'
          ? ((msg.payload?.ticks ?? 0) >= 0 ? 'dial_cw' : 'dial_ccw')
          : msg.event === 'dialDown'
            ? 'dial_press'
            : 'key_down';

        this.sendToAboard({
          type: 'input.trigger',
          operationId,
          slotKey: meta.slotKey,
          event: triggerEvent,
          context: this.lastSurface?.context ?? null,
          slotRevision: renderedSlot?.revision ?? 0,
        });
        break;
      }
    }
  }

  handleAboardFrame(frame) {
    if (!frame || typeof frame !== 'object') return;
    switch (frame.type) {
      case 'pair_pending': {
        this.pendingVerifyCode = frame.verifyCode;
        for (const ctx of this.contexts.keys()) {
          this.setKeycap(ctx, renderPairingSvgDataUri(frame.verifyCode, this.keycapSize), '');
        }
        break;
      }
      case 'pair_confirmed':
      case 'auth_ok': {
        this.pendingVerifyCode = null;
        this.renderAll();
        break;
      }
      case 'auth_rejected': {
        this.pendingVerifyCode = null;
        for (const ctx of this.contexts.keys()) {
          this.setKeycap(ctx, renderStatusSvgDataUri('未授权', frame.code || '请配对', 'error', this.keycapSize), '');
        }
        break;
      }
      case 'surface.render': {
        this.pendingVerifyCode = null;
        this.lastSurface = {
          generation: frame.generation,
          context: frame.context,
          slots: Array.isArray(frame.slots) ? frame.slots : [],
        };
        this.renderAll();
        break;
      }
      case 'surface.test_pulse': {
        this.renderAll(true);
        for (const ctx of this.contexts.keys()) {
          this.sendToHost({ event: 'showOk', context: ctx });
        }
        break;
      }
      case 'trigger.receipt': {
        const ctx = this.pendingOps.get(frame.operationId);
        this.pendingOps.delete(frame.operationId);
        if (!ctx) return;
        if (frame.outcome === 'committed' || frame.outcome === 'desktop_handoff') {
          this.sendToHost({ event: 'showOk', context: ctx });
        } else if (frame.outcome === 'confirm_pending') {
          const meta = this.contexts.get(ctx);
          const curSlot = this.lastSurface?.slots?.find(s => s.slotKey === meta?.slotKey);
          this.setKeycap(
            ctx,
            renderSlotSvgDataUri({ ...(curSlot ?? { title: '再按确认' }), tone: 'attention', confirmHint: 'confirm_pending', subtitle: '3 秒内再按一次' }, { size: this.keycapSize }),
            '',
          );
        } else {
          this.sendToHost({ event: 'showAlert', context: ctx });
        }
        break;
      }
    }
  }

  resolveSlotKey(action, settings, ctx) {
    if (typeof settings.slotKey === 'string' && /^(key_(0[1-9]|[12][0-9]|3[0-2])|dial_0[1-8])$/.test(settings.slotKey)) {
      return settings.slotKey;
    }
    if (String(action || '').endsWith('.dial')) return 'dial_01';
    if (String(action || '').endsWith('.panic')) return 'key_08';
    const existing = this.contexts.get(ctx);
    if (existing?.slotKey) return existing.slotKey;
    const used = new Set(Array.from(this.contexts.values()).map(v => v.slotKey));
    for (let i = 1; i <= 32; i++) {
      const candidate = `key_${String(i).padStart(2, '0')}`;
      if (!used.has(candidate)) return candidate;
    }
    return 'key_01';
  }

  setKeycap(ctx, imageDataUri, title = '') {
    this.sendToHost({ event: 'setImage', context: ctx, payload: { image: imageDataUri, target: 0 } });
    this.sendToHost({ event: 'setTitle', context: ctx, payload: { title, target: 0 } });
  }

  renderAll(pulse = false) {
    for (const ctx of this.contexts.keys()) {
      this.renderContext(ctx, pulse);
    }
  }

  renderContext(ctx, pulse = false) {
    if (this.pendingVerifyCode) {
      this.setKeycap(ctx, renderPairingSvgDataUri(this.pendingVerifyCode, this.keycapSize), '');
      return;
    }
    const meta = this.contexts.get(ctx);
    if (!meta) return;
    if (!this.lastSurface) {
      this.setKeycap(ctx, renderStatusSvgDataUri('Aboard', '等待连接', 'muted', this.keycapSize), '');
      return;
    }
    if (meta.mode === 'context_indicator') {
      const wsName = this.lastSurface.context?.workspaceName || '未选工作区';
      const sub = this.lastSurface.context?.panicMuted
        ? '已全局急停'
        : `第 ${this.lastSurface.context?.pageIndex ?? 1}/${this.lastSurface.context?.pageCount ?? 1} 页`;
      this.setKeycap(ctx, renderStatusSvgDataUri(wsName, sub, this.lastSurface.context?.panicMuted ? 'error' : 'running', this.keycapSize), '');
      return;
    }
    const slot = this.lastSurface.slots.find(s => s.slotKey === meta.slotKey);
    if (!slot) {
      this.setKeycap(ctx, renderStatusSvgDataUri(meta.slotKey, '空槽位', 'muted', this.keycapSize), '');
      return;
    }
    this.setKeycap(ctx, renderSlotSvgDataUri(slot, { size: this.keycapSize, pulse }), '');
  }
}
