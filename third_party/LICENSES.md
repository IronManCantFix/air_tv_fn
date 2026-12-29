# Third-Party Components and Licenses

This document lists the pinned third-party binaries and build tools used by **AIR_TV** (`linux/amd64`), their exact versions, official download sources, verified SHA-256 digests, and licenses. Upstream license/notice texts extracted from release archives are preserved inside the fnOS `.fpk` package under `app/licenses/` alongside `app/LICENSES.md`.

## Bundled Runtime Components (Included in `.fpk`)

| Component | Pinned Version | License | Upstream Source | Bundled Path in FPK |
|---|---|---|---|---|
| `scrcpy-server` | `5.2` | Apache License 2.0 | `https://github.com/Genymobile/scrcpy` | `app/share/scrcpy-server.jar` |
| `MediaMTX` | `1.23.0` | MIT License | `https://github.com/bluenviron/mediamtx` | `app/bin/mediamtx` (`app/licenses/mediamtx-LICENSE`) |
| `Android Platform Tools (adb)` | `37.0.4` | Apache License 2.0 + Third-Party Notices | `https://dl.google.com/android/repository/repository2-3.xml` | `app/bin/adb` (`app/licenses/adb-NOTICE.txt`) |
| `FFmpeg` (LGPL static Linux amd64) | `n8.1.3-1018-g945159fc5b-lgpl-8.1` (`autobuild-2026-11-30-12-45`) | GNU LGPL v2.1 or later | `https://github.com/BtbN/FFmpeg-Builds` | `app/bin/ffmpeg` (`app/licenses/ffmpeg-LICENSE.txt`) |

### Component Details

#### 1. scrcpy-server (`5.2`)
- **Project**: Genymobile scrcpy
- **License**: Apache License 2.0 (`https://github.com/Genymobile/scrcpy/blob/v5.2/LICENSE`)
- **Asset URL**: `https://github.com/Genymobile/scrcpy/releases/download/v5.2/scrcpy-server-v5.2`
- **SHA-256**: `24c077cb675b72adfa759e9d46a561585201a999fba172e196de85c71aae7e56`
- **Usage**: Standalone `raw_stream=true` H.264 server JAR pushed temporarily to `/data/local/tmp` on the target Android TV. No APK is installed on the TV and no scrcpy client binary is bundled.

#### 2. MediaMTX (`1.23.0`)
- **Project**: bluenviron/mediamtx
- **License**: MIT License (`https://github.com/bluenviron/mediamtx/blob/v1.23.0/LICENSE`)
- **Asset URL**: `https://github.com/bluenviron/mediamtx/releases/download/v1.23.0/mediamtx_v1.23.0_linux_amd64.tar.gz`
- **SHA-256**: `cd82c51ba450f2a495a54e3a2780c63cfe06fc2686ef453171b71759f1c30bbc`
- **Bundled License File**: `app/licenses/mediamtx-LICENSE` (extracted from archive `LICENSE`).

#### 3. Android SDK Platform-Tools (`37.0.4`, `adb` binary)
- **Project**: Android Open Source Project (AOSP) / Google
- **License**: Apache License 2.0 and included third-party notices
- **Asset URL**: `https://dl.google.com/android/repository/platform-tools_r37.0.4-linux.zip`
- **SHA-256**: `dc3b78d8707b2163a510bc6a4715315e7735df71282d5112544fceeb96ad9ec8`
- **Bundled License File**: `app/licenses/adb-NOTICE.txt` (extracted from archive `platform-tools/NOTICE.txt`).
- **Runtime Note**: Dynamic glibc compatibility on target fnOS x86_64 must be verified during Phase 0 / target NAS acceptance.

#### 4. FFmpeg (`n8.1.3-1018-g945159fc5b-lgpl-8.1`)
- **Project**: FFmpeg (`https://ffmpeg.org/`), static Linux x86_64 LGPL build by `BtbN/FFmpeg-Builds` (`autobuild-2026-11-30-12-45`, end-of-month build retained 2 years)
- **License**: GNU Lesser General Public License (LGPL) v2.1 or later. The `lgpl` variant intentionally omits GPL-only encoders such as `libx264`/`libx265`; AIR_TV uses `-c:v copy` remuxing only and never performs software transcoding.
- **Asset URL**: `https://github.com/BtbN/FFmpeg-Builds/releases/download/autobuild-2026-11-30-12-45/ffmpeg-n8.1.3-1018-g945159fc5b-linux64-lgpl-8.1.tar.xz`
- **SHA-256**: `254dbd9798cfd2248168239121a3385f06c6d41919051ebe11a5317c2ac2af5e`
- **Bundled License File**: `app/licenses/ffmpeg-LICENSE.txt` (extracted from archive `LICENSE.txt`).
- **Runtime Note**: Targets Linux x86_64 with glibc >= 2.28 and Linux kernel >= 4.18.

## Build-Time Tools (Not Bundled in `.fpk`)

| Tool | Pinned Version | License / Terms | Official Source | SHA-256 |
|---|---|---|---|---|
| `fnpack` | `1.3.4` | fnOS Official Developer Tool | `https://static2.fnnas.com/fnpack/fnpack-1.3.4-linux-amd64` | `f1c8579c161b4dea79cbe193343a32a52b238a77312c73ade7672880408a0269` |
| `Go` toolchain & stdlib | `1.26.2` | BSD-3-Clause | `https://go.dev/` | Managed by `actions/setup-go` |
| `Node.js` (frontend unit tests) | `22.14.0` | MIT License | `https://nodejs.org/` | Managed by `actions/setup-node` |
