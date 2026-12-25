import { readFileSync, writeFileSync, mkdirSync, existsSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { homedir } from 'node:os';

export const DECK_BRIDGE_PROTOCOL = 'aboard.deck-bridge/1';

export function discoverBridgeEndpoint(env = process.env) {
  if (env.ABOARD_DECK_BRIDGE_URL) {
    return env.ABOARD_DECK_BRIDGE_URL;
  }
  if (env.ABOARD_DECK_BRIDGE_PORT) {
    const port = Number(env.ABOARD_DECK_BRIDGE_PORT);
    if (Number.isInteger(port) && port > 0 && port <= 65535) {
      return `ws://127.0.0.1:${port}/bridge/v1/ws`;
    }
  }
  const candidates = [
    env.ABOARD_DECK_BRIDGE_FILE,
    join(homedir(), '.aboard', 'runtime', 'deck-bridge.json'),
    env.LOCALAPPDATA ? join(env.LOCALAPPDATA, 'Aboard', 'runtime', 'deck-bridge.json') : null,
  ].filter(Boolean);

  for (const file of candidates) {
    if (!existsSync(file)) continue;
    try {
      const parsed = JSON.parse(readFileSync(file, 'utf8'));
      if (parsed && parsed.host === '127.0.0.1' && Number.isInteger(parsed.port) && parsed.port > 0) {
        return `ws://127.0.0.1:${parsed.port}${parsed.wsPath || '/bridge/v1/ws'}`;
      }
    } catch {
      // Try next discovery location.
    }
  }
  return null;
}

export function createTokenStore(stateFile) {
  return {
    load() {
      if (!stateFile || !existsSync(stateFile)) return null;
      try {
        const raw = JSON.parse(readFileSync(stateFile, 'utf8'));
        return typeof raw?.deviceToken === 'string' && raw.deviceToken ? raw : null;
      } catch {
        return null;
      }
    },
    save(record) {
      if (!stateFile) return;
      mkdirSync(dirname(stateFile), { recursive: true });
      writeFileSync(stateFile, JSON.stringify(record, null, 2), { mode: 0o600 });
    },
    clear() {
      if (!stateFile || !existsSync(stateFile)) return;
      try {
        writeFileSync(stateFile, JSON.stringify({}), { mode: 0o600 });
      } catch {
        // Ignore clear failures.
      }
    },
  };
}

/**
 * Connects to Aboard Host's local 127.0.0.1 Deck Bridge WebSocket without any
 * browser Origin header (satisfies Host CSWSH security fence).
 */
export class AboardBridgeClient {
  constructor({
    bridgeHost = 'ulanzi_studio',
    hardwareModel = 'Deck Controller',
    bridgeVersion = '1.0.0',
    stateFile = '',
    endpointResolver = () => discoverBridgeEndpoint(),
    webSocketFactory = url => new WebSocket(url),
    onFrame = () => {},
    onStatus = () => {},
  }) {
    this.bridgeHost = bridgeHost;
    this.hardwareModel = hardwareModel;
    this.bridgeVersion = bridgeVersion;
    this.tokenStore = createTokenStore(stateFile);
    this.endpointResolver = endpointResolver;
    this.webSocketFactory = webSocketFactory;
    this.onFrame = onFrame;
    this.onStatus = onStatus;
    this.ws = null;
    this.stopped = false;
    this.retryDelayMs = 1000;
    this.declaredSlots = [];
    this.reconnectTimer = null;
  }

  start() {
    this.stopped = false;
    this.connect();
  }

  stop() {
    this.stopped = true;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.ws) {
      try {
        this.ws.close();
      } catch {
        // Ignore close errors.
      }
      this.ws = null;
    }
  }

  setDeclaredSlots(slotKeys) {
    this.declaredSlots = [...new Set(slotKeys)].sort();
    this.send({ type: 'slots.declare', declaredSlots: this.declaredSlots });
  }

  send(frame) {
    if (!this.ws || this.ws.readyState !== 1) return false;
    this.ws.send(JSON.stringify(frame));
    return true;
  }

  connect() {
    if (this.stopped) return;
    const url = this.endpointResolver();
    if (!url) {
      this.onStatus({ state: 'waiting_host' });
      this.scheduleReconnect();
      return;
    }
    this.onStatus({ state: 'connecting', url });
    let ws;
    try {
      ws = this.webSocketFactory(url);
    } catch {
      this.scheduleReconnect();
      return;
    }
    this.ws = ws;

    ws.addEventListener('open', () => {
      this.retryDelayMs = 1000;
      const saved = this.tokenStore.load();
      if (saved?.deviceToken) {
        this.send({
          type: 'auth',
          protocol: DECK_BRIDGE_PROTOCOL,
          bridgeHost: this.bridgeHost,
          bridgeVersion: this.bridgeVersion,
          hardwareModel: this.hardwareModel,
          deviceToken: saved.deviceToken,
          declaredSlots: this.declaredSlots,
        });
      } else {
        this.send({
          type: 'pair_request',
          protocol: DECK_BRIDGE_PROTOCOL,
          bridgeHost: this.bridgeHost,
          bridgeVersion: this.bridgeVersion,
          hardwareModel: this.hardwareModel,
          declaredSlots: this.declaredSlots,
        });
      }
    });

    ws.addEventListener('message', event => {
      let frame;
      try {
        frame = JSON.parse(typeof event.data === 'string' ? event.data : Buffer.from(event.data).toString('utf8'));
      } catch {
        return;
      }
      if (frame.type === 'pair_confirmed' && frame.deviceToken) {
        this.tokenStore.save({ deviceId: frame.deviceId, deviceToken: frame.deviceToken });
        this.onStatus({ state: 'connected', deviceId: frame.deviceId });
      } else if (frame.type === 'auth_ok') {
        this.onStatus({ state: 'connected', deviceId: frame.deviceId });
      } else if (frame.type === 'auth_rejected') {
        if (frame.code === 'UNAUTHORIZED' || frame.code === 'REVOKED') {
          this.tokenStore.clear();
        }
        this.onStatus({ state: 'rejected', code: frame.code, message: frame.message });
      }
      this.onFrame(frame);
    });

    ws.addEventListener('close', () => {
      this.ws = null;
      this.onStatus({ state: 'disconnected' });
      this.scheduleReconnect();
    });

    ws.addEventListener('error', () => {
      // Close event handles reconnect scheduling.
    });
  }

  scheduleReconnect() {
    if (this.stopped || this.reconnectTimer) return;
    const delay = this.retryDelayMs;
    this.retryDelayMs = Math.min(this.retryDelayMs * 2, 15000);
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
  }
}
