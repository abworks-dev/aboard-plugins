// Renders Aboard SurfaceSlotRender semantics into crisp inline SVG data URIs
// consumable by Ulanzi Studio (196x196), Elgato Stream Deck (144x144), and OpenDeck.

const TONE_PALETTE = {
  idle: { bg: '#111827', border: '#334155', accent: '#60a5fa', text: '#f8fafc', sub: '#94a3b8' },
  running: { bg: '#0f1d3a', border: '#2563eb', accent: '#60a5fa', text: '#eff6ff', sub: '#93c5fd' },
  attention: { bg: '#2b1b06', border: '#d97706', accent: '#fbbf24', text: '#fef3c7', sub: '#fcd34d' },
  success: { bg: '#062619', border: '#16a34a', accent: '#4ade80', text: '#dcfce7', sub: '#86efac' },
  error: { bg: '#2c0b0e', border: '#dc2626', accent: '#f87171', text: '#fee2e2', sub: '#fca5a5' },
  muted: { bg: '#18181b', border: '#3f3f46', accent: '#71717a', text: '#a1a1aa', sub: '#71717a' },
};

const ICON_PATHS = {
  sparkles: 'M12 3l1.8 5.2L19 10l-5.2 1.8L12 17l-1.8-5.2L5 10l5.2-1.8L12 3Z',
  check: 'M5 13l4 4L19 7',
  shield: 'M12 3L5 6v6c0 4.5 3 7.8 7 9 4-1.2 7-4.5 7-9V6l-7-3Z',
  message: 'M20 15a2 2 0 0 1-2 2H8l-4 4V6a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2Z',
  workflow: 'M4 4h6v6H4V4Zm10 10h6v6h-6v-6ZM7 10v7h7',
  bell: 'M12 4a5 5 0 0 1 5 5v4l2 2H5l2-2V9a5 5 0 0 1 5-5Zm-2 14a2 2 0 0 0 4 0',
  layers: 'M12 3L3 8l9 5 9-5-9-5ZM3 13l9 5 9-5',
  terminal: 'M4 17l6-5-6-5M12 19h8',
  devices: 'M3 5h12v10H3V5Zm13 4h5v10h-5V9Z',
  square: 'M6 6h12v12H6V6Z',
};

function escapeXml(str = '') {
  return String(str)
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&apos;');
}

function truncate(str = '', maxChars = 10) {
  const chars = Array.from(String(str));
  return chars.length > maxChars ? `${chars.slice(0, maxChars - 1).join('')}…` : chars.join('');
}

export function renderSlotSvgDataUri(slot, { size = 196, pulse = false } = {}) {
  const pal = TONE_PALETTE[slot?.tone] ?? TONE_PALETTE.idle;
  const iconPath = ICON_PATHS[slot?.icon] ?? ICON_PATHS.sparkles;
  const title = escapeXml(truncate(slot?.title || slot?.slotKey || 'Aboard', 9));
  const subtitle = escapeXml(truncate(slot?.subtitle || '', 12));
  const badge = slot?.badge ? escapeXml(truncate(slot.badge, 4)) : '';
  const confirmTag = slot?.confirmHint === 'confirm_pending'
    ? '再按确认'
    : slot?.confirmHint === 'double_tap'
      ? '2x'
      : slot?.confirmHint === 'desktop'
        ? '桌面'
        : '';
  const strokeWidth = pulse ? 10 : 6;
  const borderColor = pulse ? '#38bdf8' : pal.border;

  const svg = [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 196 196">`,
    `<rect x="6" y="6" width="184" height="184" rx="28" fill="${pal.bg}" stroke="${borderColor}" stroke-width="${strokeWidth}"/>`,
    badge
      ? `<rect x="132" y="18" width="46" height="28" rx="14" fill="${pal.accent}"/><text x="155" y="38" text-anchor="middle" font-family="sans-serif" font-size="18" font-weight="700" fill="#09090b">${badge}</text>`
      : '',
    confirmTag
      ? `<text x="22" y="34" font-family="sans-serif" font-size="15" font-weight="600" fill="${pal.sub}">${escapeXml(confirmTag)}</text>`
      : '',
    `<g transform="translate(70,42) scale(2.35)" fill="none" stroke="${pal.accent}" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="${iconPath}"/></g>`,
    `<text x="98" y="138" text-anchor="middle" font-family="sans-serif" font-size="24" font-weight="700" fill="${pal.text}">${title}</text>`,
    subtitle
      ? `<text x="98" y="168" text-anchor="middle" font-family="sans-serif" font-size="17" fill="${pal.sub}">${subtitle}</text>`
      : '',
    `</svg>`,
  ].join('');

  return `data:image/svg+xml;base64,${Buffer.from(svg, 'utf8').toString('base64')}`;
}

export function renderPairingSvgDataUri(verifyCode, size = 196) {
  const code = escapeXml(String(verifyCode || '----'));
  const svg = [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 196 196">`,
    `<rect x="6" y="6" width="184" height="184" rx="28" fill="#0f172a" stroke="#38bdf8" stroke-width="6"/>`,
    `<text x="98" y="54" text-anchor="middle" font-family="sans-serif" font-size="20" font-weight="600" fill="#93c5fd">Aboard 配对</text>`,
    `<text x="98" y="114" text-anchor="middle" font-family="monospace" font-size="44" font-weight="700" letter-spacing="4" fill="#f8fafc">${code}</text>`,
    `<text x="98" y="158" text-anchor="middle" font-family="sans-serif" font-size="16" fill="#94a3b8">请在控制台确认</text>`,
    `</svg>`,
  ].join('');
  return `data:image/svg+xml;base64,${Buffer.from(svg, 'utf8').toString('base64')}`;
}

export function renderStatusSvgDataUri(label, sub = '', tone = 'muted', size = 196) {
  return renderSlotSvgDataUri({ title: label, subtitle: sub, icon: 'devices', tone }, { size });
}
