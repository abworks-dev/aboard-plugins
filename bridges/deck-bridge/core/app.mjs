#!/usr/bin/env node
import { join } from 'node:path';
import { homedir } from 'node:os';
import { AboardBridgeClient } from './bridge-client.mjs';
import { DeckSlotController } from './slot-controller.mjs';

/**
 * Parses startup arguments from BOTH:
 * 1. Ulanzi Studio:  node app.mjs 127.0.0.1 <port> <pluginUUID> <registerEvent> <info>
 * 2. Stream Deck / OpenDeck: node app.mjs -port <port> -pluginUUID <uuid> -registerEvent <ev> -info <info>
 */
export function parseHostArgs(argv = process.argv.slice(2)) {
  const flags = {};
  for (let i = 0; i < argv.length; i++) {
    if (argv[i].startsWith('-') && i + 1 < argv.length) {
      flags[argv[i].replace(/^-+/, '')] = argv[i + 1];
      i++;
    }
  }
  if (flags.port && flags.pluginUUID && flags.registerEvent) {
    return {
      host: '127.0.0.1',
      port: Number(flags.port),
      pluginUUID: flags.pluginUUID,
      registerEvent: flags.registerEvent,
      infoRaw: flags.info || '{}',
      bridgeHost: process.env.ABOARD_BRIDGE_HOST || 'stream_deck',
      keycapSize: 144,
    };
  }
  if (argv.length >= 4) {
    return {
      host: argv[0] || '127.0.0.1',
      port: Number(argv[1]),
      pluginUUID: argv[2],
      registerEvent: argv[3],
      infoRaw: argv[4] || '{}',
      bridgeHost: process.env.ABOARD_BRIDGE_HOST || 'ulanzi_studio',
      keycapSize: 196,
    };
  }
  throw new Error('Missing deck host startup arguments (expected Ulanzi Studio or Stream Deck CLI args)');
}

export function startDeckBridgeRuntime(argv = process.argv.slice(2)) {
  const cfg = parseHostArgs(argv);
  let info = {};
  try {
    info = JSON.parse(cfg.infoRaw);
  } catch {
    // Ignore optional info parse failure.
  }
  const hardwareModel = info?.devices?.[0]?.name || (cfg.bridgeHost === 'ulanzi_studio' ? 'Ulanzi Deck' : 'Stream Deck');
  const stateFile = process.env.ABOARD_DECK_STATE_FILE || join(homedir(), '.aboard', `deck-bridge-${cfg.bridgeHost}.json`);

  const hostWs = new WebSocket(`ws://${cfg.host}:${cfg.port}`);
  const sendToHost = payload => {
    if (hostWs.readyState === 1) {
      hostWs.send(JSON.stringify(payload));
    }
  };

  let controller;
  const aboardClient = new AboardBridgeClient({
    bridgeHost: cfg.bridgeHost,
    hardwareModel,
    stateFile,
    onFrame: frame => controller.handleAboardFrame(frame),
  });

  controller = new DeckSlotController({
    sendToHost,
    sendToAboard: frame => aboardClient.send(frame),
    keycapSize: cfg.keycapSize,
  });

  hostWs.addEventListener('open', () => {
    sendToHost({ event: cfg.registerEvent, uuid: cfg.pluginUUID });
    aboardClient.start();
  });

  hostWs.addEventListener('message', event => {
    try {
      const msg = JSON.parse(typeof event.data === 'string' ? event.data : Buffer.from(event.data).toString('utf8'));
      controller.handleHostMessage(msg);
    } catch {
      // Ignore malformed host frames.
    }
  });

  hostWs.addEventListener('close', () => {
    aboardClient.stop();
  });

  return { hostWs, aboardClient, controller };
}

if (import.meta.url === `file://${process.argv[1]?.replaceAll('\\', '/')}`) {
  startDeckBridgeRuntime();
}
