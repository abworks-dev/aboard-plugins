import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { test } from 'node:test';

const { validateJSON } = await import(pathToFileURL(resolve('bindings/host_runtime.mjs')));
const market = JSON.parse(readFileSync(new URL('../market.json', import.meta.url)));
const fixtures = JSON.parse(readFileSync('testdata/contracts/plugin-modules.json'));

// Index v1 has no trust, provider, platform or scope declaration.
function discoveryOnly(item) {
  return {
    packageId: item.id, version: item.version, origin: 'third-party',
    state: 'discoverable', license: item.license, source: item.path,
    providers: [], supportedScopes: [], admission: 'unknown', operations: [],
    reasonCodes: ['legacy.metadata'],
  };
}

const validate = (type, value) => validateJSON(type, JSON.stringify(value));

test('all existing index entries are representable without claiming scope or trust', () => {
  for (const item of market.items) {
    const release = discoveryOnly(item);
    validate('PluginReleaseV1', release);
    assert.throws(() => validate('PluginReleaseV1', {...release, operations: ['install']}));
    assert.throws(() => validate('PluginReleaseV1', {...release, state: 'installed'}));
  }
});

test('compare authored dependency requirements and exact selection independently', () => {
  const [, view] = fixtures;
  const {bindings} = view.value;
  const {providers: [provider]} = fixtures[0].value.releases[0];
  const dependency = provider.dependencies[0];
  validate('PluginProviderV1', {...provider, dependencies: [dependency,
    {...dependency, targetId: 'record.page', targetKind: 'contribution', consumer: 'view', relation: 'optional'},
    {...dependency, targetId: 'workflow.review', consumer: 'definition', relation: 'required'},
    {...dependency, targetId: 'legacy.runtime', targetKind: 'environment', relation: 'conflict'},
  ]});
  for (const binding of bindings) {
    validate('PluginPurposeBindingV1', binding);
    assert.throws(() => validate('PluginPurposeBindingV1', {...binding, package: {...binding.package, artifactDigest: undefined}}));
  }
  assert.notEqual(bindings[0].purposeId, bindings[1].purposeId);
});

test('unrecognized scopes and code injection are rejected by the public format', () => {
  const {providers: [provider]} = fixtures[0].value.releases[0];
  const [contribution] = provider.contributions;
  assert.throws(() => validate('PluginUIContributionV1', {...contribution, scope: 'both'}));
  assert.throws(() => validate('PluginUIContributionV1', {...contribution, script: 'invalid'}));
});
