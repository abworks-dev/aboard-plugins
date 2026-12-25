# AG-001 Pi 1.5.0 License/Provenance Clearance & B1 Plugins Apache-2.0 Audit

Date: `2026-12-25`  
Audit Tool: `tools/ag001_license_audit.py` + `tools/test_ag001_license_audit.py`  
Evidence Directory: `.data/logs/ag001-clearance-20261225/`  
Frozen Artifacts Status: `delivery/agent-runtime-1.0.0/**` inspected **strictly read-only** (zero mutations).

---

## 1. Executive Summary: Cleared vs Remaining Hard Gates

| Gap / Gate ID | Frozen `delivery/` Status | Candidate Archive Status | Verdict & Factual Evidence |
|---|---|---|---|
| **AG001-GAP-01-NODE-LICENSE** | Open (immutable frozen ZIP lacks `NODE-LICENSE`) | **Cleared in Candidate** | **BOTH** bundled Node.js `v24.22.1` binaries (`win-x64/node.exe` & `linux-x64/bin/node`) cryptographically matched official `https://nodejs.org/dist/v24.22.1/SHASUMS256.txt` + `node-v24.22.1-linux-x64.tar.xz` bit-for-bit. Official `NODE-LICENSE` (`5888dbb9...`, MIT primary header + multi-component notice bundle) embedded in both candidate ZIPs. |
| **AG001-GAP-02-THIRD-PARTY-NOTICES** | Open (immutable frozen ZIP lacks notices) | **Cleared in Candidate** | Audit-grade `THIRD_PARTY_NOTICES.txt` (`1445b9ff...`, `16,480` B) covering Node.js `v24.22.1` + all `90/90` locked npm packages + full MIT/BSD-3-Clause/Apache-2.0/0BSD/Unlicense attribution embedded in both candidate ZIPs. |
| **AG001-GAP-03-NPM-TOP-LEVEL-LICENSE-FILES** | Metadata verified (`90/90` permissive) | **Cleared with Aggregated Notices** | Deep inspection of all `90` locked npm packages + all `11` extra ESM/CJS/subpath stubs confirmed **100% permissive** (`41` MIT, `36` Apache-2.0, `11` BSD-3-Clause, `1` 0BSD, `1` Unlicense; **0** GPL/AGPL/LGPL/MPL/SSPL/BSL/Commons-Clause). All `11` packages omitting top-level `LICENSE` files (`8` MIT, `3` Apache-2.0) are attributed individually in `THIRD_PARTY_NOTICES.txt`. |
| **AG001-GAP-04-SYNTHETIC-PROVENANCE** | **Remaining Hard Gate** | **Remaining Hard Gate** | Frozen closures originate from local synthetic acceptance exports (`synthetic.fixed.agent.008` / `synthetic.fixed.agent.012.linux`) with no pinned upstream Aboard Git commit or clean-room source rebuild proof. |
| **AG001-GAP-05-BINDINGS-DRIFT** | Informational (Open) | Informational (Open) | `bindings/host_runtime.mjs` differs between Windows (`64398353...`) and Linux (`c122f22d...`); unified clean-room rebuild will align both. |
| **AG001-GAP-06-NO-EXTERNAL-DISTRIBUTION-CLEARANCE** | **Remaining Hard Gate** | **Remaining Hard Gate** | `externalDistributionCleared: false`, `commercialRedistributionCleared: false`. Replacing frozen `delivery/agent-runtime-1.0.0/` requires explicit release rebuild authorization + resolving GAP-04 via clean-room Pi rebuild + legal sign-off. |
| **B1 Apache-2.0 Plugins Repo Audit** | — | **Cleared (`21/21` official plugins)** | Root `LICENSE` (Apache-2.0), `NOTICE`, and `THIRD_PARTY_NOTICES.txt` verified; all `21/21` official plugins (including all `5` `plugins/notification/` plugins) declare `Apache-2.0`, `0` `package.json` files, all `23/23` compiled third-party Go modules verified strictly permissive (`0` GPL/AGPL/Commons-Clause), and SPDX 2.3 SBOM exported to `.data/logs/ag001-clearance-20261225/all-21-plugins.spdx.json`. |

---

## 2. Cryptographic Verification of Frozen Pi 1.5.0 Closures & Node.js `v24.22.1`

### Frozen `delivery/agent-runtime-1.0.0/` (Read-Only Verified)
- **Windows (`windows-amd64`)**:
  - `aboard.agent.runtime-assets-1.0.0-windows-amd64.zip`: `168,921,518` B, SHA-256 `6a6f15dfe614086c4670794b44ca426f2015b3a194f61d392006392011d9edc2` (`pin.json` match, `manifestSha256` `e5fb8512443e9a8e783f2949cba2e7b75a8c0e8a28f9e691a934e21522dfa7fd`, `10,903/10,903` payload file hashes verified).
  - Bundled `node.exe` (`93,915,464` B): SHA-256 `d702daa815eabbff763c7d3808e235cf031cf2ca70211b56847bc72f51e240e5` — **EXACT MATCH** to `win-x64/node.exe` in official `https://nodejs.org/dist/v24.22.1/SHASUMS256.txt` (`fdfbffc969c0f604beff0124d409b33a43b53f5c681d6220f80023e0d6df9dc4`).
- **Linux (`linux-amd64`)**:
  - `aboard.agent.runtime-assets-1.0.0-linux-amd64.zip`: `201,551,903` B, SHA-256 `11d463b9e94c772e3e421fd000173fe55dafe8a3c32d6a13cb7b50008a8b0129` (`pin.json` match, `manifestSha256` `c25dd2b52913d88b5636303318d3218a703bf2637812f8fbccf50ae5de801800`, `10,903/10,903` payload file hashes verified).
  - Official `https://nodejs.org/dist/v24.22.1/node-v24.22.1-linux-x64.tar.xz` (`32,026,916` B): SHA-256 `6c172a9ab6718f7b801fb5a7bd486af2ee5e32758086a04b84fcce2aa77095e6` (**EXACT MATCH** to `SHASUMS256.txt`).
  - Extracted `node-v24.22.1-linux-x64/bin/node` (`126,879,696` B): SHA-256 `e32e2d16081cf644f88392934288086e7662529d0d43277c34f7aad2207cfafb` — **EXACT MATCH** to bundled Linux `node`.
- **Official Node.js `v24.22.1` `LICENSE`**:
  - Extracted from `node-v24.22.1-linux-x64.tar.xz` (`node-v24.22.1-linux-x64/LICENSE`) AND verified identical to `https://raw.githubusercontent.com/nodejs/node/v24.22.1/LICENSE`: `157,609` B, SHA-256 `5888dbb9a1d2b18f2c3e6c5f6af1b39de658372b402a0577b002777f14c62ace` (primary Node.js MIT license header + bundled sub-component notices including GNU Autoconf build-script exception).

---

## 3. Deep Inspection of the 11 npm Packages Without Top-Level `LICENSE` Files

All `90/90` locked packages in `runtimes/agent-js/package-lock.json` carry non-empty `integrity`, `resolved`, and permissive SPDX licenses (`79` include top-level `LICENSE*` files; all `11` remaining packages below were deep-inspected inside the frozen ZIPs, plus all `11` extra `package.json` entries under `node_modules/` were verified to be ESM/CJS/subpath entry stubs with zero hidden third-party packages):

| Package | Version | SPDX | Category | Author / Holder | Bundled Evidence in Frozen ZIP |
|---|---|---|---|---|---|
| `@earendil-works/pi-agent-core` | `1.5.0` | `MIT` | permissive | Mario Zechner | `package.json` (`MIT`) + `README.md` (`## License: MIT`) |
| `@earendil-works/pi-ai` | `1.5.0` | `MIT` | permissive | Mario Zechner | `package.json` (`MIT`) + `README.md` (`## License: MIT`) |
| `@earendil-works/pi-schema` | `1.5.0` | `MIT` | permissive | Earendil Works | `package.json` (`MIT`) + nested `LICENSES/typebox-LICENSE` (verified `MIT`) |
| `@earendil-works/pi-telemetry` | `1.5.0` | `MIT` | permissive | Mario Zechner | `package.json` (`MIT`) + `README.md` (`## License: MIT`) |
| `@cordisjs/core` | `3.18.1` | `MIT` | permissive | Shigma | `package.json` (`MIT`) + `README.md` license badge |
| `@aws-sdk/credential-provider-http` | `3.972.83` | `Apache-2.0` | permissive | AWS SDK for JavaScript Team | `package.json` (`Apache-2.0`) |
| `@aws-sdk/credential-provider-login` | `3.972.88` | `Apache-2.0` | permissive | AWS SDK for JavaScript Team | `package.json` (`Apache-2.0`) |
| `@aws-sdk/nested-clients` | `3.998.0` | `Apache-2.0` | permissive | AWS SDK for JavaScript Team | `package.json` (`Apache-2.0`) |
| `data-uri-to-buffer` | `4.0.1` | `MIT` | permissive | Nathan Rajlich | `package.json` (`MIT`) + full MIT license & copyright text in `README.md` |
| `proxy-agent-negotiate` | `1.1.0` | `MIT` | permissive | Nathan Rajlich | `package.json` (`MIT`), `TooTallNate/proxy-agents` |
| `standardwebhooks` | `1.1.1` | `MIT` | permissive | Standard Webhooks | `package.json` (`MIT`) |

---

## 4. Deterministic Candidate Clearance Asset Archives (Non-Mutating)

Built under `.data/logs/ag001-clearance-20261225/dist/` without modifying frozen `delivery/`. Every original payload file (`10,903` files) is copied bit-for-bit, `NODE-LICENSE` and `THIRD_PARTY_NOTICES.txt` are embedded, `manifest.json` (`files[]` sorted) and `candidate-*-pin.json` are regenerated deterministically, verified identical across two consecutive builds, and re-audited:

| Candidate Archive | Size (B) | Archive SHA-256 | Manifest SHA-256 | 2-Build Repro & Re-Audit |
|---|---:|---|---|---|
| `aboard.agent.runtime-assets-1.0.0-candidate-windows-amd64.zip` | `169096107` | `d37b4cbc91da4c94c72904353761f367cd889be4c15dc52e2a962fe3e5cd0e16` | `c90eca99daca1e72378611723b9d7e7026998c7f7299bef81ba55a5266afd299` | PASS (`10,905` files, `pinVerified=true`) |
| `aboard.agent.runtime-assets-1.0.0-candidate-linux-amd64.zip` | `201726492` | `cfd08709394ea2cd9a017b354be295041f2163db40296c470c7d94acb1e5d427` | `be757c187e301ca6bbe79950806aea80356d39c866e9b61cf43bff9e4bf5d267` | PASS (`10,905` files, `pinVerified=true`) |

---

## 5. B1 Apache-2.0 Plugins Repository Audit (All 21 Official Plugins)

- Root `LICENSE` (`Apache-2.0`), `NOTICE`, and `THIRD_PARTY_NOTICES.txt` verified present.
- Audited all `21/21` official plugins under `plugins/` (`skip_domains=()`, confirmed independently by both `tools/ag001_license_audit.py` and `tools/plugin_ctl.py audit-licenses --sbom-out .data/logs/ag001-clearance-20261225/all-21-plugins.spdx.json`):
  - **18 pure Go stdlib + locked Aboard SDK plugins** (`0` third-party Go modules, `0` npm packages, `Apache-2.0`): `business/desk`, `knowledge/{external-connector,index-attachment,retrieval-terms,semantic-index,semantic-retrieval,source-pdf,source-srt,source-txt,source-vtt,source-xlsx}`, `notification/{dingtalk,email,feishu,webhook,wecom}`, `workflow/{dsl-converter,n8n-adapter}`.
  - **3 Eino-backed plugins** (`Apache-2.0`, `0` npm packages): `agent/eino-adk@1.1.0`, `workflow/eino-engine@2.1.0`, `workflow/studio@2.1.0` — all **23/23** compiled third-party Go modules verified strictly permissive (`Apache-2.0`, `MIT`, `BSD-2-Clause`, `BSD-3-Clause`, `Apache-2.0 AND MIT` with upstream `NOTICE` preserved for `gopkg.in/yaml.v3@v3.0.1`; **0** GPL/AGPL/LGPL/MPL/SSPL/BSL/Commons-Clause).

---

## 6. Reproducible Commands

```powershell
# Unit & fail-closed negative tests (GPL / contradicting license file / missing license / tampered hash / determinism)
python -B -m unittest -v tools/test_ag001_license_audit.py

# Full AG-001 + B1 clearance audit & deterministic candidate ZIP verification (offline using cached upstream/ or with --fetch-network --download-linux-tar)
python -B tools/ag001_license_audit.py --go "C:\Users\ASUS\go\pkg\mod\golang.org\toolchain@v0.0.1-go1.27.2.windows-amd64\bin\go.exe" --out .data/logs/ag001-clearance-20261225
```
