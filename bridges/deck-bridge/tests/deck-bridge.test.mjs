import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DeckSlotController } from '../core/slot-controller.mjs';
import { parseHostArgs } from '../core/app.mjs';
import { packAll } from '../pack.mjs';

test('parseHostArgs supports both Ulanzi Studio positional args and Stream Deck flag args', () => {
  const ulanzi = parseHostArgs(['127.0.0.1', '3906', 'com.aboard.ulanzistudio.deckbridge', 'registerPlugin', '{}']);
  assert.equal(ulanzi.port, 3906);
  assert.equal(ulanzi.bridgeHost, 'ulanzi_studio');
  assert.equal(ulanzi.keycapSize, 196);

  const sd = parseHostArgs(['-port', '28196', '-pluginUUID', 'abc', '-registerEvent', 'registerPlugin', '-info', '{}']);
  assert.equal(sd.port, 28196);
  assert.equal(sd.bridgeHost, 'stream_deck');
  assert.equal(sd.keycapSize, 144);
});

test('DeckSlotController end-to-end Managed Slots pairing, dynamic render, trigger context guard, and double-tap feedback', () => {
  const hostOutbound = [];
  const aboardOutbound = [];
  const ctrl = new DeckSlotController({
    sendToHost: msg => hostOutbound.push(msg),
    sendToAboard: msg => aboardOutbound.push(msg),
    keycapSize: 196,
    debounceMs: 0,
  });

  // 1. Ulanzi key appears -> declares slot key_01 to Aboard.
  ctrl.handleHostMessage({
    event: 'willAppear',
    action: 'com.aboard.ulanzistudio.deckbridge.slot',
    context: 'ctx-1',
    payload: { settings: { slotKey: 'key_01', mode: 'managed_slot' } },
  });
  assert.equal(aboardOutbound.at(-1).type, 'slots.declare');
  assert.deepEqual(aboardOutbound.at(-1).declaredSlots, ['key_01']);

  // 2. Pairing pending -> renders 4-digit verify code SVG directly onto keycap!
  ctrl.handleAboardFrame({ type: 'pair_pending', pairId: 'p-1', verifyCode: '7391' });
  const pairImg = hostOutbound.findLast(m => m.event === 'setImage');
  assert.ok(pairImg.payload.image.startsWith('data:image/svg+xml;base64,'));
  const decodedPairSvg = Buffer.from(pairImg.payload.image.split(',')[1], 'base64').toString('utf8');
  assert.match(decodedPairSvg, /7391/);

  // 3. Aboard pushes live Managed Slots surface.render for workspace.
  ctrl.handleAboardFrame({
    type: 'surface.render',
    generation: 3,
    context: { workspaceId: 'ws-dev', workspaceName: '研发工作区', openEpoch: 'ep-7', pageIndex: 1, pageCount: 2, panicMuted: false },
    slots: [
      { slotKey: 'key_01', actionKind: 'approval.queue', title: '待审阅', subtitle: '2 项待审', icon: 'check', tone: 'attention', badge: '2', confirmHint: 'double_tap', revision: 9 },
    ],
  });
  const slotImg = hostOutbound.findLast(m => m.event === 'setImage');
  const decodedSlotSvg = Buffer.from(slotImg.payload.image.split(',')[1], 'base64').toString('utf8');
  assert.match(decodedSlotSvg, /待审阅/);
  assert.match(decodedSlotSvg, />2</);

  // 4. User presses Ulanzi physical key -> forwards input.trigger with exact openEpoch + revision + 32-hex operationId!
  ctrl.handleHostMessage({ event: 'keyDown', context: 'ctx-1', payload: {} });
  const trigger = aboardOutbound.at(-1);
  assert.equal(trigger.type, 'input.trigger');
  assert.equal(trigger.slotKey, 'key_01');
  assert.equal(trigger.context.workspaceId, 'ws-dev');
  assert.equal(trigger.context.openEpoch, 'ep-7');
  assert.equal(trigger.slotRevision, 9);
  assert.match(trigger.operationId, /^[0-9a-f]{32}$/);

  // 5. Double-tap confirm_pending -> updates keycap with "再按确认" prompt.
  ctrl.handleAboardFrame({ type: 'trigger.receipt', operationId: trigger.operationId, outcome: 'confirm_pending', code: 'DOUBLE_TAP_REQUIRED' });
  const confirmImg = hostOutbound.findLast(m => m.event === 'setImage');
  const decodedConfirm = Buffer.from(confirmImg.payload.image.split(',')[1], 'base64').toString('utf8');
  assert.match(decodedConfirm, /再按确认/);

  // 6. Second press committed -> sends showOk to Ulanzi Studio; rejected stale context -> sends showAlert!
  ctrl.handleHostMessage({ event: 'keyDown', context: 'ctx-1', payload: {} });
  const trigger2 = aboardOutbound.at(-1);
  ctrl.handleAboardFrame({ type: 'trigger.receipt', operationId: trigger2.operationId, outcome: 'committed', code: 'OK' });
  assert.equal(hostOutbound.at(-1).event, 'showOk');

  ctrl.handleHostMessage({ event: 'keyDown', context: 'ctx-1', payload: {} });
  const trigger3 = aboardOutbound.at(-1);
  ctrl.handleAboardFrame({ type: 'trigger.receipt', operationId: trigger3.operationId, outcome: 'rejected', code: 'STALE_CONTEXT' });
  assert.equal(hostOutbound.at(-1).event, 'showAlert');
});

test('packAll generates valid Ulanzi (4-seg plugin / 5-seg action UUID), Stream Deck, and OpenDeck packages', () => {
  const tmp = mkdtempSync(join(tmpdir(), 'aboard-deck-pack-'));
  try {
    const dirs = packAll(tmp);
    assert.equal(dirs.length, 3);

    const ulanziManifest = JSON.parse(readFileSync(join(tmp, 'com.aboard.deckbridge.ulanziPlugin', 'manifest.json'), 'utf8'));
    assert.equal(ulanziManifest.UUID.split('.').length, 4);
    for (const act of ulanziManifest.Actions) {
      assert.ok(act.UUID.split('.').length >= 5, `Ulanzi action UUID must have 5+ segments: ${act.UUID}`);
    }

    const sdManifest = JSON.parse(readFileSync(join(tmp, 'com.aboard.deckbridge.sdPlugin', 'manifest.json'), 'utf8'));
    assert.equal(sdManifest.SDKVersion, 2);

    const odManifest = JSON.parse(readFileSync(join(tmp, 'com.aboard.deckbridge.opendeck', 'manifest.json'), 'utf8'));
    assert.ok(odManifest.OS.some(o => o.Platform === 'linux'));
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});
