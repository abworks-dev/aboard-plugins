#!/usr/bin/env node
import { cpSync, mkdirSync, rmSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = dirname(fileURLToPath(import.meta.url));
const VERSION = '1.0.0';

function buildUlanziManifest() {
  // Ulanzi Studio strictly requires 4-segment plugin UUID and 5-segment action UUIDs.
  return {
    Author: 'Aboard',
    Name: 'Aboard Deck Bridge',
    Description: '将 Ulanzi D100/D200/D200X 接入 Aboard 工作区托管槽位（Slot 1–32），自动随工作区刷新键帽与安全触发。',
    Icon: 'resources/icon.svg',
    Version: VERSION,
    UUID: 'com.aboard.ulanzistudio.deckbridge',
    Type: 'JavaScript',
    CodePath: 'plugin/app.mjs',
    Actions: [
      {
        Name: 'Aboard 托管槽位',
        Icon: 'resources/slot.svg',
        UUID: 'com.aboard.ulanzistudio.deckbridge.slot',
        PropertyInspectorPath: 'property-inspector/inspector.html',
        Controllers: ['Keypad'],
      },
      {
        Name: 'Aboard 托管旋钮',
        Icon: 'resources/slot.svg',
        UUID: 'com.aboard.ulanzistudio.deckbridge.dial',
        PropertyInspectorPath: 'property-inspector/inspector.html',
        Controllers: ['Encoder'],
      },
      {
        Name: 'Aboard 工作区指示',
        Icon: 'resources/icon.svg',
        UUID: 'com.aboard.ulanzistudio.deckbridge.context',
        PropertyInspectorPath: 'property-inspector/inspector.html',
        Controllers: ['Keypad'],
      },
      {
        Name: 'Aboard 全局急停',
        Icon: 'resources/icon.svg',
        UUID: 'com.aboard.ulanzistudio.deckbridge.panic',
        PropertyInspectorPath: 'property-inspector/inspector.html',
        Controllers: ['Keypad'],
      },
    ],
    OS: [
      { Platform: 'windows', MinimumVersion: '10' },
      { Platform: 'mac', MinimumVersion: '12' },
    ],
  };
}

function buildStreamDeckManifest(isOpenDeck = false) {
  return {
    SDKVersion: 2,
    Author: 'Aboard',
    Name: isOpenDeck ? 'Aboard Deck Bridge (OpenDeck)' : 'Aboard Deck Bridge',
    Description: 'Connect Stream Deck / OpenDeck keys and dials to Aboard Managed Slots (Slot 1–32).',
    Category: 'Aboard',
    CategoryIcon: 'resources/icon.svg',
    Icon: 'resources/icon.svg',
    Version: VERSION,
    CodePath: 'plugin/app.mjs',
    Nodejs: { Version: '20' },
    PropertyInspectorPath: 'property-inspector/inspector.html',
    Actions: [
      {
        UUID: 'com.aboard.deckbridge.slot',
        Name: 'Aboard Managed Slot',
        Tooltip: '动态托管槽位（随 Aboard 工作区自动刷新）',
        Icon: 'resources/slot.svg',
        Controllers: ['Keypad'],
        States: [{ Image: 'resources/slot.svg' }],
      },
      {
        UUID: 'com.aboard.deckbridge.dial',
        Name: 'Aboard Managed Dial',
        Tooltip: '动态托管旋钮',
        Icon: 'resources/slot.svg',
        Controllers: ['Encoder'],
        States: [{ Image: 'resources/slot.svg' }],
      },
      {
        UUID: 'com.aboard.deckbridge.context',
        Name: 'Aboard Active Workspace',
        Tooltip: '显示当前活跃工作区与急停状态',
        Icon: 'resources/icon.svg',
        Controllers: ['Keypad'],
        States: [{ Image: 'resources/icon.svg' }],
      },
    ],
    OS: isOpenDeck
      ? [
          { Platform: 'windows', MinimumVersion: '10' },
          { Platform: 'mac', MinimumVersion: '12' },
          { Platform: 'linux', MinimumVersion: '0' },
        ]
      : [
          { Platform: 'windows', MinimumVersion: '10' },
          { Platform: 'mac', MinimumVersion: '12' },
        ],
    Software: { MinimumVersion: '6.4' },
  };
}

const DEFAULT_ICON_SVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 144 144"><rect x="8" y="8" width="128" height="128" rx="24" fill="#0f172a" stroke="#38bdf8" stroke-width="6"/><path d="M36 96L72 34l36 62H88l-16-28-16 28H36Z" fill="#38bdf8"/></svg>`;
const DEFAULT_SLOT_SVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 144 144"><rect x="8" y="8" width="128" height="128" rx="24" fill="#111827" stroke="#60a5fa" stroke-width="6"/><rect x="34" y="34" width="32" height="32" rx="6" fill="#60a5fa"/><rect x="78" y="34" width="32" height="32" rx="6" fill="#334155"/><rect x="34" y="78" width="32" height="32" rx="6" fill="#334155"/><rect x="78" y="78" width="32" height="32" rx="6" fill="#334155"/></svg>`;

export function packAll(outDir = join(ROOT, 'dist')) {
  const absOut = resolve(outDir);
  mkdirSync(absOut, { recursive: true });
  const targets = [
    { dir: 'com.aboard.deckbridge.ulanziPlugin', manifest: buildUlanziManifest() },
    { dir: 'com.aboard.deckbridge.sdPlugin', manifest: buildStreamDeckManifest(false) },
    { dir: 'com.aboard.deckbridge.opendeck', manifest: buildStreamDeckManifest(true) },
  ];

  const outputs = [];
  for (const t of targets) {
    const dest = join(absOut, t.dir);
    rmSync(dest, { recursive: true, force: true });
    mkdirSync(join(dest, 'plugin'), { recursive: true });
    mkdirSync(join(dest, 'property-inspector'), { recursive: true });
    mkdirSync(join(dest, 'resources'), { recursive: true });
    cpSync(join(ROOT, 'core'), join(dest, 'plugin'), { recursive: true });
    cpSync(join(ROOT, 'property-inspector'), join(dest, 'property-inspector'), { recursive: true });
    writeFileSync(join(dest, 'resources', 'icon.svg'), DEFAULT_ICON_SVG, 'utf8');
    writeFileSync(join(dest, 'resources', 'slot.svg'), DEFAULT_SLOT_SVG, 'utf8');
    writeFileSync(join(dest, 'manifest.json'), JSON.stringify(t.manifest, null, 2) + '\n', 'utf8');
    outputs.push(dest);
  }
  return outputs;
}

if (import.meta.url === `file://${process.argv[1]?.replaceAll('\\', '/')}`) {
  const outIdx = process.argv.indexOf('--out');
  const outDir = outIdx >= 0 && process.argv[outIdx + 1] ? process.argv[outIdx + 1] : join(ROOT, 'dist');
  const built = packAll(outDir);
  console.log(`Packed ${built.length} deck bridge targets into ${resolve(outDir)}`);
}
