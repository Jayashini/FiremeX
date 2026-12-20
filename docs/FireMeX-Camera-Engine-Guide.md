<!-- PDF page 1 -->

# FireMeX Camera Engine

A step-by-step guide to building a lightweight alternative to go2rtc for RTSP snapshots and AI detection.

## The decision

Build a Go module inside the existing FireMeX add-on. Let FFmpeg read the camera stream. Share its latest valid JPEG between the live view and the detector. Keep the existing Home Assistant and browser camera options.

> Start with the six-frame test on pages 4–5. Repeat it on Garden before building the settings screen. If the real camera fails, keep the working go2rtc route in service.

## How to use this guide

| Pages | Work | Result |
| --- | --- | --- |
| 2–3 | Understand the change | Trace one image from camera to AI. |
| 4–6 | Prove the connection | Run the Go probe, then test Garden. |
| 7–10 | Build the engine | Read, share and recover fresh frames. |
| 11–14 | Integrate FireMeX | Add secure storage, API routes, UI and AI. |
| 15–17 | Package and verify | Test on HAOS and measure capacity. |
| 18–20 | Release and operate | Switch safely, troubleshoot and consult sources. |

## What has been verified

A local synthetic H.264 stream produced six valid JPEGs through FFmpeg and FireMeX’s existing Go validator. The direct EZVIZ connection, HAOS build and full AI workflow still need the tests in this guide.

## A practical definition of success

An administrator adds Garden once in FireMeX. Two users can open its preview while AI continues in the background. If the camera goes offline, both users see the outage and the detector stops accepting old images. When the connection returns, monitoring resumes without another installation.

Project baseline fa3c42b     /     20 December 2026     /     Design version 1.0

---

<!-- PDF page 2 -->

## Why Garden needed a different path

The original integration could list the camera. Home Assistant could show video. The separate operation that returned a still image timed out even when invoked inside Home Assistant.

### Three ways a picture can reach FireMeX

| Route | Who produces the JPEG? | Evidence |
| --- | --- | --- |
| Original EZVIZ entity | Home Assistant asks FFmpeg for a still from the camera. | Snapshot timed out after about 10 seconds. The exact cause remains open. |
| Working Garden setup | go2rtc supplies a JPEG. A Generic Camera exposes it through Home Assistant. | The dashboard and AI worked in the user’s test. Preserve this route for rollback. |
| Proposed direct RTSP | FFmpeg inside FireMeX reads the camera. Go keeps the latest valid JPEG. | Tested with a simulated camera. Garden still needs a direct test from the target app. |

### What changes for the customer

The administrator installs FireMeX on Home Assistant OS (HAOS) and selects Direct RTSP. They enter the camera address and credentials once. FireMeX then owns that connection. A Home Assistant entity ID alone does not provide those credentials.

Existing cameras can stay on the Home Assistant route. The new route does not create a Generic Camera inside Home Assistant. Publishing FireMeX images back to Home Assistant would be a separate feature.

### The part of go2rtc being replaced

The working setup gives Home Assistant a still image at /api/frame.jpeg?src=garden. A new direct camera can skip that HTTP handoff. Its Go worker returns the JPEG in memory to FireMeX. There is no reason to run an additional public image server.

### Scope for the first release

Support RTSP over TCP, a JPEG preview, periodic AI samples, multiple cameras, health reporting and automatic recovery. Keep WebRTC, recording, audio, camera movement, automatic discovery and video redistribution outside this release.

> FireMeX is experimental. Keep independent fire alarms and established response procedures in service. A working feed or a negative AI result cannot establish that an area is safe.

---

<!-- PDF page 3 -->

## Follow one image through FireMeX

RTSP is the protocol used to open and control a camera stream. FFmpeg decodes compressed video, such as H.264, and exports selected pictures as JPEGs. Go manages the process and decides which picture is fresh enough to use.

```mermaid
flowchart TD
    A[RTSP camera] --> B[FFmpeg worker]
    B --> C[Latest valid JPEG]
    C --> D[Frame router]
    H[Home Assistant snapshot] --> D
    D --> E[Live Feed]
    D --> F[AI detector]
    F --> G[Incident evidence]
```

### The important boundary

A provider is a piece of code that returns a frame for a saved camera. The application chooses the provider from the saved source type. Home Assistant keeps its authenticated snapshot client. Direct RTSP uses the new engine. A browser webcam continues to upload from its own page.

### What the pipe carries

FFmpeg writes a sequence of JPEG files to standard output. A pipe is the private connection that lets Go read those bytes immediately. The worker does not write every preview frame to disk.

### Why one shared frame matters

If three operators watch Garden while AI is active, all four consumers can read the same JPEG. A slow inference request never blocks the video reader. A new picture replaces the previous one in memory. The incident system keeps the exact picture it analyzed.

> The existing Live Feed refreshes still images. Two JPEGs per second can give a useful preview, but cannot provide smooth full-rate video or audio. Raising the preview rate and adding WebRTC are separate decisions.

---

<!-- PDF page 4 -->

## 01   Prepare a repeatable test

Work on a development branch or disposable checkout. Keep the active Garden installation unchanged. Run shell commands from the repository root unless a different directory is specified.

### 1. Record the baseline

1. Back up the FireMeX app and verify the backup can be restored in a test environment. Record the app version, camera name, zone and AI setting. Protect backups that contain secrets or incident images.
2. Confirm that camera.garden_snapshots shows motion and that the last inference time advances with Live Feed closed. Record one minute of refresh times as a comparison.
3. Check the tools below. Use the repository’s Go version. Use Node 24 for the UI and Docker for the later ARM64 build. MediaMTX is only a temporary source of test video on the development computer.

```bash
git status --short
git rev-parse --short HEAD
go version
ffmpeg -version
ffmpeg -hide_banner -h muxer=mpjpeg
mediamtx --version
node --version
(cd backend && go test ./...)
```

### 2. Create the local test camera

Create lab.yml in a temporary directory outside the repository. Use MediaMTX v1.21.0 with these settings. Keep the server on loopback. Test only with synthetic footage. On the Mac, install missing lab tools with Homebrew as needed. Use brew install ffmpeg mediamtx for the two media tools.

```yaml
moq: false
rtspAddress: 127.0.0.1:18554
rtspTransports: [tcp]
rtmp: false
hls: false
webrtc: false
srt: false
api: false
metrics: false
pprof: false
playback: false
paths:
  garden: {}
```

Start mediamtx lab.yml in terminal A from that directory. Check that the only listener is 127.0.0.1:18554. If the port is in use, choose another unused local port in the configuration and both commands on page 5.

---

<!-- PDF page 5 -->

## 02   Run the six-frame probe

In terminal B, publish a moving test pattern. Leave it running. In a disposable checkout save the Go code below as backend/cmd/frameprobe/main.go. Create the parent directory first.

```bash
ffmpeg -hide_banner -loglevel error -nostdin -re \
  -f lavfi -i testsrc2=size=320x180:rate=10 \
  -c:v libx264 -preset ultrafast -tune zerolatency -g 10 \
  -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:18554/garden
```

```go
package main

import (
    "fmt"
    "io"
    "mime/multipart"
    "os"
    "strconv"
    "github.com/firemex/backend/internal/cameras"
)

func main() {
    r := multipart.NewReader(os.Stdin, "firemex")
    for i := 1; i <= 6; i++ {
        p, err := r.NextPart()
        if err != nil { panic("missing JPEG part") }
        n, err := strconv.Atoi(p.Header.Get("Content-Length"))
        if err != nil || n < 1 || n > cameras.MaxBytes ||
            p.Header.Get("Content-Type") != "image/jpeg" {
            panic("bad JPEG header")
        }
        b, err := io.ReadAll(io.LimitReader(p, int64(n)+1))
        if err != nil || len(b) != n { panic("bad JPEG length") }
        f, err := cameras.NewFrame(b)
        if err != nil || f.ContentType != "image/jpeg" {
            panic("bad JPEG data")
        }
        fmt.Printf("%d %dx%d %d bytes %s\n",
            i, f.Width, f.Height, len(f.Data), f.SampleID)
    }
}
```

In terminal C, run the following from backend. Stop terminals B and A with Ctrl+C after the test.

```bash
ffmpeg -hide_banner -loglevel error -nostdin \
  -rtsp_transport tcp -i rtsp://127.0.0.1:18554/garden \
  -map 0:v:0 -an -vf fps=2 -frames:v 6 -c:v mjpeg -q:v 4 \
  -f mpjpeg -boundary_tag firemex pipe:1 | go run ./cmd/frameprobe
```

> Pass when six lines show 320x180, positive byte counts and different sample IDs. The local trial returned 8,830–9,277 bytes per JPEG. Byte sizes vary. This probe exits on invalid input. Production workers must return errors and recover.

---

<!-- PDF page 6 -->

## 03   Test the real Garden camera

The first real test answers one question. Can a single FFmpeg process read fresh images from the TY1 without asking go2rtc or Home Assistant for them?

### 1. Prepare the camera and network

Use the working Garden configuration as your reference. Confirm the camera’s current LAN address, RTSP access, port 554 and path /ch1/main. Use an authorized read-only camera account where supported. Avoid changing video encryption settings as part of this test.

Leave the working setup installed. Some cameras limit simultaneous clients. If a second session fails, schedule a short supervised test with other readers paused, then restore them. Never interrupt active monitoring without alternate coverage.

### 2. Collect six frames on the Mac

From backend in a private zsh terminal, run this short test. At the hidden prompt enter a complete RTSP URL using the camera’s address and percent-encoded credentials. The shape is rtsp://USER:SECRET@CAMERA_IP:554/ch1/main. Never paste a real URL into the guide, logs or a ticket. If the prompt is cancelled, abort the test.

```bash
(
  set -o pipefail
  read -rs 'CAMERA_URL?Private RTSP URL: ' || exit 1
  printf '\n'
  ffmpeg -nostdin -hide_banner -loglevel quiet \
    -rtsp_transport tcp -timeout 8000000 -i "$CAMERA_URL" \
    -map 0:v:0 -an -vf fps=2 -frames:v 6 -c:v mjpeg -q:v 4 \
    -f mpjpeg -boundary_tag firemex pipe:1 | go run ./cmd/frameprobe
)
```

Hidden input avoids shell history. FFmpeg’s process arguments can still expose the URL to privileged or same-user tools. Use a trusted test host. The socket timeout is in microseconds. Cancel after 20 seconds if the test stalls.

### 3. Decide whether to continue

Six valid frames justify building a minimal worker. Confirm motion with a harmless visible change in the later preview. Repeat from the ARM64 app on page 15. A Mac success does not prove that the VM has the same network access or FFmpeg build.

> If Garden fails, isolate the cause using page 19. Keep go2rtc available. The original timeout alone does not prove that TCP or a persistent process will fix it.

---

<!-- PDF page 7 -->

## 04   Define the Go module

Create backend/internal/cameraengine. Keep it independent of HTTP handlers and database queries. A small routing layer in a separate package can import both the new engine and the existing cameras package without creating an import cycle.

### Suggested file layout under backend/internal

| File | Responsibility |
| --- | --- |
| cameraengine/manager.go | Own the map of active workers, start limits, demand and shutdown. |
| cameraengine/worker.go | Own one camera’s run loop, deadlines, retry policy and health. |
| cameraengine/ffmpeg.go | Construct fixed arguments, launch the child and reap it. |
| cameraengine/reader.go | Parse bounded multipart JPEGs and call cameras.NewFrame. |
| cameraengine/latest.go | Hold one immutable frame and its local arrival time. |
| frames/router.go | Select a source by the authorized camera row and return cameras.Frame. |
| cameras/snapshot.go | Retain the existing Home Assistant fetcher and frame validator. |

### Give both consumers the same contract

Define a small interface at the boundary used by the controller and detector. The key includes the organization and database camera ID. Never key a direct worker by display name, password or URL.

```go
type Key struct { OrgID, CameraID uint }

type FrameSource interface {
    Get(context.Context, models.Camera) (cameras.Frame, error)
}
```

1. Load the authorized camera before calling Get. For home_assistant, delegate to the existing service using EntityID.
2. For rtsp, ask the manager for the latest frame using Key. Resolve private configuration only when starting a worker. Return a typed starting or stale error immediately if needed.
3. For browser, retain browser-frame uploads. Reject unsupported types explicitly. Do not silently fall back to an unrelated camera.

> Unit test the router with fake providers before starting any video process. A direct camera must generate zero requests to Home Assistant’s camera proxy.

---

<!-- PDF page 8 -->

## 05   Start and supervise FFmpeg

FFmpeg handles RTSP authentication, video decoding and JPEG encoding. The Go worker owns its lifetime. Use one long-running process per active saved camera. On Bookworm, confirm the demuxer supports -timeout. Page 5 used a six-frame limit only to make the test finish.

### Build a fixed argument list

```go
args := []string{
    "-nostdin", "-hide_banner", "-loglevel", "error",
    "-rtsp_transport", "tcp", "-timeout", "8000000",
    "-i", privateURL, "-map", "0:v:0", "-an",
    "-vf", "fps=2", "-c:v", "mjpeg", "-q:v", "4",
    "-f", "mpjpeg", "-boundary_tag", "firemex", "pipe:1",
}
cmd := exec.CommandContext(attemptCtx, ffmpegPath, args...)
cmd.Env = []string{"LANG=C"}
```

Use an absolute installed path such as /usr/bin/ffmpeg in the Debian image. Construct privateURL with net/url and url.UserPassword from approved fields. Never concatenate a shell command. Keep credentials out of errors, traces and metrics.

### Run each attempt in this order

1. Derive an attempt context from the worker context. Attach a bounded, redacting stderr writer that accepts all bytes and stores only recognized error categories. Discard any unrecognized text.
2. Open StdoutPipe, check its error, then call Start. On a start failure, release resources and report a sanitized status. Only a successfully started process needs Wait.
3. Start a watchdog. Run the reader from page 9. The watchdog cancels the attempt if no first frame arrives or valid frames stop. Closing a viewer’s HTTP request must not cancel a shared worker.
4. On cancellation, malformed output or end of stream, cancel the child, close the reader if necessary, finish the read loop and call Wait exactly once. Join the watchdog before retrying. Never run two readers on one pipe.
5. Classify the failure. If the manager requested a stop, exit without retrying. Otherwise use the retry policy on page 10.

> Use the minimal child environment above so camera processes do not inherit the Home Assistant Supervisor token or database credentials. Verify the actual packaged build accepts every flag.

---

<!-- PDF page 9 -->

## 06   Keep one safe, fresh frame

The mpjpeg output wraps each JPEG in a separate message with a content type and length. This allows Go to find image boundaries even when one operating-system read contains only half an image.

### Turn the probe into a production reader

1. Replace the six-iteration loop with a loop that ends on cancellation or a read error. Change every panic into a returned error. The manager must survive malformed frames.
2. Read each part with multipart.NewReader using the same boundary, firemex. Require image/jpeg and a valid positive length. Reject lengths above cameras.MaxBytes before allocating.
3. Read at most the declared length plus one byte. Reject short and oversized data. Use cameras.NewFrame once per received JPEG. It checks size, dimensions and full decoding, then creates ReceivedAt and SampleID.
4. Publish only validated JPEGs. Keep the previous sample only until its freshness deadline. Reject a malformed stream and restart that attempt rather than draining arbitrary data.

### Shared memory contract

```go
type Latest struct {
    mu      sync.RWMutex
    frame   cameras.Frame
    arrived time.Time
}

func (s *Latest) Read(maxAge time.Duration) (cameras.Frame, bool) {
    s.mu.RLock()
    defer s.mu.RUnlock()
    if s.arrived.IsZero() || time.Since(s.arrived) >= maxAge {
        return cameras.Frame{}, false
    }
    return s.frame, true
}
```

On publish, lock briefly, assign the new frame and time.Now(), then unlock. Keep the monotonic arrival time for age checks and the UTC receipt time for display. Treat published bytes as read-only. A consumer that modifies data must copy it first.

> Keep the same SampleID on repeated reads. A new ID means a newly received image. It cannot prove that the camera sensor is showing a new scene. Use a visible movement test to detect freezes.

---

<!-- PDF page 10 -->

## 07   Manage demand and recovery

Each active camera has one owner. Its worker starts when detection is enabled or a preview is requested. It stops when neither needs it. Never launch FFmpeg separately for each HTTP request.

### Reconcile demand

1. On startup and after configuration changes, read the saved RTSP cameras. Reconcile AI demand periodically so background monitoring works without an open dashboard. Distinguish a failed database query from a successful empty result.
2. A preview request renews a short viewing lease. Under a mutex, insert a starting entry before launching its goroutine. Simultaneous requests for the same key then reuse it. Release the lock before network or process work.
3. When AI is off and the lease expires, cancel and join the worker. On credential change or deletion, invalidate its generation, clear the frame and stop the old worker before starting another. Reject late frames from old generations.
4. Reserve a slot before starting. Prioritize monitored cameras over previews. Reject extra previews when full. Explicitly flag any AI camera that cannot obtain a slot.

### Suggested starting values to measure

| Condition | Action |
| --- | --- |
| Start or restart | Mark starting. Allow 15 seconds for a first valid JPEG. |
| Valid frame arrives | Mark live. Publish immediately. Reset failure count after 30 seconds of steady frames. |
| Frame age reaches 5 seconds | Refuse stale reads and mark unavailable. Cancel and restart a stalled worker. |
| Temporary failure | Retry after 1, 2, 4, 8, 16 and then 30 seconds, with small random delays to spread reconnects. |
| Confirmed bad credentials | Pause retries and request corrected credentials. Keep ambiguous errors separate. |
| No viewer and AI disabled | Stop after a 20-second lease. Stop immediately on delete or shutdown. |

> Start with one active camera in the lab. Raise the cap only after measuring capacity. A worker that is receiving images can still have an unhealthy detector. Report both states separately.

---

<!-- PDF page 11 -->

## 08   Store camera details privately

Today, Home Assistant holds camera credentials. Direct RTSP moves that responsibility into FireMeX. Keep secrets out of models.Camera because current list and create handlers serialize camera rows.

### Extend the data model

| Record | Proposed fields and rules |
| --- | --- |
| Existing cameras | Keep ID, organization_id, display_name, zone and ai_enabled. Add rtsp to the source allowlist. Generate an opaque rtsp.<random-id> for the existing non-null entity_id. Never route it to HA. |
| New camera_connections | One row per direct camera. Use camera_id as primary key and reference the camera. Store encrypted connection data, key version, nonce, revision and updated_at. Resolve ownership through the camera row. |
| Encrypted payload | Store host, port, path, username and password together. Return only approved metadata to administrators. No connection payload in camera lists. |

### Implement the migration

1. Add a separate model under backend/models. Register it after Camera in backend/main.go’s AutoMigrate call. Verify the actual database constraint. Do not change existing source defaults or delete old rows.
2. Create the camera and connection in one transaction. Bind encrypted data to the organization ID, camera ID and schema version. On update, increment the revision and invalidate the previous worker only after commit.
3. Delete the private connection explicitly in the same transaction that soft-deletes the camera. A soft delete does not trigger a database cascade. Preserve historical incident references according to the evidence policy.

### Protect the key

Use a reviewed authenticated encryption library such as Go’s standard AES-GCM implementation with a fresh nonce for every write. Load the key from a dedicated protected secret. Never derive it from the administrator password, setup key or Supervisor token.

For a local pilot, restrict the key file to the FireMeX service user. A key stored in the same backup as ciphertext cannot protect against theft of that complete backup. Document independent recovery and key rotation before distribution.

> Test a restore with and without the correct key. A missing key must block the affected direct connection and offer credential re-entry. Never overwrite existing encrypted data with a newly generated key.

---

<!-- PDF page 12 -->

## 09   Add the camera API

Register routes in backend/main.go. Keep protected routes behind RequireAuth and administrative writes behind RequireAdmin. Preserve the existing ingress protections. The table shows proposed paths relative to /api.

| Method and route | Access | Expected behavior |
| --- | --- | --- |
| POST /cameras/rtsp/test | Admin | Open one bounded test, return safe metadata, release the slot and save nothing. |
| POST /cameras | Admin | Extend AddCamera for rtsp. Return 201 with a public camera object. |
| PATCH /cameras/:id/rtsp | Admin | Replace approved connection fields, increment the revision and restart safely. |
| GET /cameras/:id/frame | Member | Return a fresh JPEG for an authorized server camera. Use 503 when warming up or stale. |
| GET /cameras/:id/health | Member | Return state, frame age, last receipt, retry time and sanitized reason. |
| PATCH /cameras/:id/detection and DELETE /cameras/:id | Admin | Extend the existing handlers to reconcile demand or remove the worker. |

### Example create request

```json
{
  "source_type": "rtsp", "display_name": "Garden Direct",
  "zone": "Garden", "ai_enabled": false,
  "connection": {
    "host": "192.0.2.25", "port": 554, "path": "/ch1/main",
    "username": "CAMERA_USER", "password": "REDACTED"
  }
}
```

The address above is a documentation placeholder. Replace it only in the private form. Refactor the existing required entity_id binding so it applies to HA and browser sources. Reject a client-supplied entity ID for direct cameras.

> Look up every saved camera by ID and organization before access. Return 404 for missing or foreign cameras, 400 for invalid input, 403 for insufficient role and 429 for test limits. Use no-store for images and diagnostics. Keep the existing HA snapshot route compatible.

---

<!-- PDF page 13 -->

## 10   Validate access and build the UI

A camera form lets the server initiate network connections. Limit that ability to the authorized camera network, even for an authenticated administrator.

### Validate before every test, save and start

1. For the pilot, accept a numeric camera address from an explicit approved subnet or address list. Set port 554 by default. Permit only configured camera ports. Apply the same checks to stored records after configuration changes.
2. Reject loopback, link-local, multicast, unspecified, metadata, Supervisor, container and management addresses. Normalize IPv4-mapped IPv6 before checking. Permit loopback only in the isolated page 5 lab.
3. Require a camera path beginning with one slash. Reject control characters, fragments, embedded credentials, arbitrary protocols and raw FFmpeg options. Use a camera-specific path allowlist for the pilot.
4. Bound JSON size, field lengths, concurrent tests and total test time. Restrict worker network egress to approved destinations, including redirects. Use a trusted encrypted UI connection. Plain RTSP over TCP does not encrypt footage.
5. Keep private URLs out of browser storage, GET parameters, audit payloads and debug reports. Restrict process inspection. If local command-line exposure is unacceptable, require a different credential handoff before release.

### Update the Preact screens

The admin pages live under frontend/src/pages. Find CameraFrame.tsx under frontend/src/components/common and api.ts under frontend/src.

| Source file | Change |
| --- | --- |
| admin/AddDevice.tsx | Add Direct RTSP to SourceType. Show host, port, path, username and masked password. Test first, then save. Clear secrets on exit. |
| admin/Livefeed.tsx | Extend the camera type. Select the frame endpoint by source and numeric ID. Keep browser handling intact. Show connection state and age. |
| CameraFrame.tsx | Accept a resolved frame path. Keep one request in flight. Start at 500 ms after success for direct feeds. Slow retries on errors and clear timers on unmount. |
| api.ts | Reuse API and INGRESS_WRITE_HEADERS for writes. Keep same-origin authentication and HA ingress prefixes. Do not hard-code the server address. |

> Invalidate test results after edits. Always repeat validation on the server. Never display credentials in preview errors.

---

<!-- PDF page 14 -->

## 11   Connect the dashboard and AI

Both consumers already share snapshot logic. Replace the concrete Home Assistant dependency at their boundary with the router on page 7. Leave the trained model and incident thresholds unchanged during rollout.

### Wire the Go application

1. In backend/main.go, create the HA service as today. Construct the engine with the application context, then the router. Inject the router into both the controller and detection worker. Update constructors, types and tests together.
2. In backend/controllers/camera.go, keep the original HA entity validation. Add a numeric-ID frame handler for the new route. Read the authorized camera row and return its validated frame bytes and content type. Test the new routes against existing Gin routes at startup.
3. In backend/internal/detection/worker.go, change the server call from Get(ctx, cam.EntityID) to Get(ctx, cam). The existing reconciliation excludes browser webcams. Explicitly allow only HA and RTSP server sources.
4. Preserve LastSampleID comparisons, timestamps and the original frame passed into the incident store. Recheck direct-frame freshness after waiting for the inference lock. Skip expired frames and report camera unavailable.
5. In backend/controllers/detection.go, retain Detector.Cancel on toggle. Reconcile the camera manager after commit. A disabled detector may still have an active viewer. A deleted camera must stop both paths.
6. During shutdown, use the existing signal context to stop workers. Wait for detector, HTTP shutdown and child cleanup inside the existing 20-second shutdown budget. Do not leave FFmpeg processes running.

### Keep the two clocks separate

| Camera production | AI consumption |
| --- | --- |
| Suggested 2 JPEGs per second. The reader replaces the latest frame immediately. | Existing default interval is 2,000 ms. Each turn reads the newest eligible sample. There is no queue of old frames. |
| A viewer can ask for the same frame twice. The SampleID stays unchanged. | If the previous sample was already processed, skip duplicate inference. Record the time of actual completion. |

> Test with Live Feed closed. Last inference must continue advancing for an enabled direct camera. Test with the model offline too. A live picture and an unavailable detector must appear as separate conditions.

---

<!-- PDF page 15 -->

## 12   Package the ARM64 add-on

The current app uses a Debian Bookworm runtime, an aarch64 manifest, s6 services, PostgreSQL and a Python inference service. The Go backend can own FFmpeg directly. A separate go2rtc service is unnecessary for the direct path.

### 1. Build the runtime

Edit deploy/homeassistant/Dockerfile. Add ffmpeg to the existing runtime apt-get install list. Keep the existing cleanup. Include a build check like the one below, then repeat the six-frame test with the packaged binary.

```dockerfile
RUN ffmpeg -version \
 && ffmpeg -hide_banner -h demuxer=rtsp 2>&1 | grep -q rtsp_transport \
 && ffmpeg -hide_banner -h muxer=mpjpeg 2>&1 | grep -q boundary_tag \
 && ffmpeg -hide_banner -encoders 2>&1 | grep -q ' mjpeg '
```

Maintain the non-root firemex runtime user. Confirm it can read the private key and execute FFmpeg. Keep ingress, homeassistant_api and existing services. Avoid adding host networking, public media ports or privileged access for this feature.

### 2. Build a test copy

Run the existing staging script from the repository root after committing the intended source changes on a development branch. The script archives backend, frontend and firemex-model from HEAD. Uncommitted source edits are absent.

```bash
git status --short
APP_DIR="$(bash deploy/homeassistant/stage-local-app.sh)"
printf '%s\n' "$APP_DIR"
test -f "$APP_DIR/backend/internal/cameraengine/manager.go"
docker build --platform linux/arm64 -t firemex:rtsp-lab "$APP_DIR"
docker run --rm --entrypoint /usr/bin/ffmpeg firemex:rtsp-lab -version
```

### 3. Verify inside Home Assistant OS

For local testing, in the staged copy only, remove the image entry from config.yaml for a local build. Give the test app a distinct name, version and slug such as firemex_rtsp_lab. Copy the staged directory to /addons/firemex_rtsp_lab on a test HAOS instance. Refresh the app store, install the local app and configure its own setup key.

> Use the new Test Connection action from the running app. Also run a known valid six-frame stream through the packaged reader. Confirm the TY1 address is reachable from that container. Check a changing preview, AI monitoring with the page closed, app restart and VM reboot. The current manifest uses manual boot. Verify the intended startup setting explicitly.

---

<!-- PDF page 16 -->

## 13   Test failure and recovery

Use a separate test database and mock inference responses. Use synthetic footage or authorized recorded clips for incident tests. Never stage a real fire or release smoke to evaluate the system.

### Automated checks

```bash
(cd backend && gofmt -l internal/cameraengine internal/frames)
(cd backend && go vet ./... && go test ./...)
(cd backend && go test -race ./...)
(cd frontend && npm ci && npm run build)
```

Run race tests on a supported development host with the required C toolchain. Add tests to CI explicitly. A successful Go or UI build does not exercise camera recovery.

| Test | How to run it | Pass condition |
| --- | --- | --- |
| Multipart input | Split a JPEG across reads, send two parts together, then supply a short image, bad length and oversized input. | Only complete validated frames reach the buffer. The process stays alive. |
| Frame age | Use a fake clock. Read the same frame twice, then advance to the expiry threshold. | Same ID before expiry. No preview or new AI work on expired input. |
| Concurrent viewers | Open three tabs while monitoring Garden. Close tabs one by one. | One child per active camera. AI keeps it alive after all tabs close. |
| Stall and crash | Stop the test publisher, simulate a blocked pipe and terminate a test child separately. | Stale state appears, old picture is hidden, retry is bounded and fresh samples resume. |
| Authorization | Test anonymous, operator, admin and foreign-organization requests. Check payloads and logs. | Only admins change sources. Foreign reads fail. No stored secret appears in responses. |
| Incident accuracy | Inject a known positive model result for frame A while frame B arrives. | Stored evidence corresponds to A. Duplicate processing does not create extra incidents. |
| Lifecycle | Change credentials, delete during reconnect, restart the app and restore a backup. | No orphan processes, resurrected workers or leaked credentials. Existing HA and webcam flows still work. |

> A timeout, expired JPEG or camera outage is a monitoring fault. Never translate it into a “no fire detected” result.

---

<!-- PDF page 17 -->

## 14   Measure camera capacity

Begin with Garden alone. Increase to two and then four independent feeds only if the previous run passes. Record the VM’s CPU allocation, RAM, codec, resolution and stream rate alongside every result.

### Budget for the detector

The existing worker serializes inference. If one inference takes 350 ms, four cameras need roughly 1.4 seconds of model time per round. That leaves 0.6 seconds inside a two-second target for scheduling, capture and storage. Six cameras would already require 2.1 seconds before overhead.

The numbers above are illustrative. Measure actual end-to-end intervals per camera. Sampling two JPEGs per second does not guarantee that FFmpeg decodes only two input frames per second.

### Proposed pilot acceptance criteria

| Measure | Starting target to validate |
| --- | --- |
| First picture | Valid image within 15 seconds in each of 10 cold starts. |
| Frame freshness | After warm-up, at least 95% of served frames are under 2 seconds old. Never serve frames aged 5 seconds or more. |
| AI cadence | With a 2-second configured interval, 95% of inference completion gaps stay under 3 seconds per camera in steady state. |
| Recovery | After restoring a test source, fresh frames return within 60 seconds. Investigate every missed reconnect. |
| Resources | Run one hour at each load, then 24 hours at the chosen limit. Keep measurable CPU and memory headroom. No growing child count, repeated crashes or unbounded queues. |

### Record the result for each load

| Cameras | First frame | 95th percentile AI gap | CPU / RAM peak | Result |
| --- | --- | --- | --- | --- |
| 1 | Pending | Pending | Pending | Untested |
| 2 | Pending | Pending | Pending | Untested |
| 4 | Pending | Pending | Pending | Untested |

If the budget fails, cap the supported camera count, test a lower-resolution camera substream or tune the model. Re-evaluate small smoke and flame visibility after any resolution change. Test model accuracy separately from transport reliability.

---

<!-- PDF page 18 -->

## 15   Switch Garden safely

Keep the current Garden Snapshots camera available until the direct path passes both the HAOS tests and an extended run. Make the change reversible without deleting historical evidence.

### Before switching

1. Save a verified rollback backup. Record the current image tag, app configuration, original camera ID and zone. Check whether other cameras, users or automations depend on the standalone go2rtc add-on.
2. Publish the tested ARM64 build through the project’s normal release process. Match the image tag to the manifest version. Record the digest, FFmpeg build configuration, third-party notices and source availability. Confirm the installed app actually uses the new image.
3. Keep the new direct feature optional. Create Garden Direct with AI off. Check the preview using a visible movement. If the TY1 allows only one viewer, use a supervised change window and immediately restore the old connection on failure.

### Change one camera at a time

4. Avoid two active incident pipelines for the same camera. Disable detection for the old entry, enable it for Garden Direct and verify new sample times immediately. Keep independent fire coverage during the switch.
5. Compare the observed frame with the real scene. Close the dashboard and verify repeated inference completions. Check a controlled camera interruption and recovery. Verify evidence with a safe recorded fixture in the test environment.
6. If no other services rely on it, temporarily stop the separately installed go2rtc add-on. Verify Garden Direct after a FireMeX restart and the intended HAOS startup sequence. Do not disable Home Assistant’s built-in streaming integration.

### If the new path fails

Disable AI on Garden Direct and close its previews. Wait for the direct worker to stop. Restart the standalone add-on if paused. Confirm a fresh Generic Camera snapshot, re-enable the original Garden Snapshots entry and verify inference times resume.

If an older app build is required, use the verified backup and compatible schema. Preserve incident data produced since the backup before restoring. Never drop camera tables to revert a feature.

> Retire the standalone app only after the measured trial passes and every dependency has moved. Keeping it installed but stopped makes the first rollback simpler.

---

<!-- PDF page 19 -->

## Troubleshooting and release checks

Locate the first failing step before changing the camera, model or network. Compare the direct connection with the known working setup one variable at a time.

| Symptom | First check | Next action |
| --- | --- | --- |
| No first frame | Compare the camera IP, port, path and RTSP setting with the working source. | Check the VM route and concurrent client limit. Test the packaged FFmpeg flags. |
| Mac passes, HAOS fails | Compare binary versions, app permissions, allowed destinations and network access. | Run the same bounded probe from the app. Loopback inside the app means the app itself. |
| Authentication rejected | Check the local camera account and URL encoding. | Correct credentials privately. Avoid retry loops and raw FFmpeg logs. |
| JPEG parts rejected | Compare the boundary string, content type and declared byte count. | Re-run the synthetic probe with the packaged binary. Check the image limits. |
| Preview works, AI is idle | Check ai_enabled, reconciliation, frame age, sample ID and model health. | Compare last image and last inference times. Inspect detector backlog. |
| Image looks frozen | Compare a known scene change with receipt time and image content. | A static scene can legitimately repeat. Investigate sustained identical output without declaring safety. |
| Load climbs with viewers | Count processes per saved camera and check lease expiry. | Fix duplicate starts. Slow preview refresh before increasing capacity. |

### Suggested implementation order

1. Merge the tested probe, frame reader and unit tests. Keep the demo script independent.
2. Add worker ownership, lifecycle, bounded retries and the frame router behind a disabled development switch.
3. Add the private connection model, admin routes and Preact controls. Review authentication and backups before enabling direct connections.
4. Build the add-on, run the failure matrix and record capacity. Approve the release only when rollback has been rehearsed and the supported limits are documented.

> Keep a sanitized record of version, camera ID, state, frame age, reconnect count, last inference, resource peaks and test outcome. Never attach raw camera URLs or private images to routine diagnostics.

---

<!-- PDF page 20 -->

## Source map and further reading

Project observations are based on FireMeX revision fa3c42b. Proposed package names, routes, timeouts and acceptance targets are design choices. Check local changes before starting implementation.

### FireMeX files to read first

| Repository location | What to inspect |
| --- | --- |
| scripts/demo/snapshot-bridge.py | Continuous FFmpeg example for the earlier webcam demo. Its simple path validation does not support /ch1/main unchanged. |
| backend/internal/cameras/snapshot.go | Frame validation, unique sample IDs, size limits, shared requests and HA caching. |
| backend/internal/detection/worker.go | Background discovery, sample deduplication, serial inference and incident evidence. |
| backend/main.go and backend/models/camera.go | Migration order, routing, signal handling and existing camera identity. |
| deploy/homeassistant | Dockerfile, config.yaml, stage-local-app.sh and the s6 backend service. |

### Technical references

- [go2rtc  /  JPEG endpoint and FFmpeg conversion](https://github.com/AlexxIT/go2rtc/blob/master/internal/mjpeg/README.md)
- [FFmpeg  /  RTSP transport and timeouts](https://ffmpeg.org/ffmpeg-protocols.html#rtsp)
- [FFmpeg  /  Frame rate filter](https://ffmpeg.org/ffmpeg-filters.html#fps)
- [Go  /  Child processes and standard output pipes](https://pkg.go.dev/os/exec#Cmd.StdoutPipe)
- [Go  /  Multipart image reader](https://pkg.go.dev/mime/multipart#Reader.NextPart)
- [MediaMTX  /  Publishing with FFmpeg](https://mediamtx.org/docs/publish/ffmpeg)
- [Home Assistant  /  Test an app and rebuild a local image](https://contributors.home-assistant.io/apps/guides/testing/)
- [Home Assistant  /  App configuration](https://contributors.home-assistant.io/apps/reference/configuration/)
- [OWASP  /  Limit server-side network requests](https://cheatsheetseries.owasp.org/cheatsheets/Server_Side_Request_Forgery_Prevention_Cheat_Sheet.html)
- [OWASP  /  Manage application secrets](https://cheatsheetseries.owasp.org/cheatsheets/Secrets_Management_Cheat_Sheet.html)
- [Licensing  /  FFmpeg distribution guidance](https://ffmpeg.org/legal.html)
- [Licensing  /  go2rtc MIT license](https://github.com/AlexxIT/go2rtc/blob/master/LICENSE)

### Evidence limits

The local test used macOS ARM64, Go 1.26.5, FFmpeg 9.0.2 and MediaMTX 1.21.0. It ran against a copy of the current snapshot validator. No physical camera, production credentials, model inference or HAOS installation was used in that test.

The design reimplements a narrow function using FFmpeg and Go. If any go2rtc source is later copied, preserve the applicable license notices. Review the actual FFmpeg build and distribution obligations before shipping.
