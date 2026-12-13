# Noctalia / Niri Kura Widget Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:dispatching-parallel-agents and superpowers:subagent-driven-development.

**Goal:** Build a native Noctalia v5.6+ plugin (`kura`) in `integrations/noctalia-kura/` and install it into `~/.config/noctalia/plugins/kura` so Niri/Noctalia users can monitor Kura uploads, targets, and errors in real time and control sync/pause/retries from the bar or Niri keybindings.

**Architecture:**
- `manifest.json`: Plugin metadata, `entryPoints` (`main`, `barWidget`, `panel`, `settings`), and `defaultSettings`.
- `Main.qml`: Central state controller (`pluginApi.mainInstance`) using `XMLHttpRequest` against Kura's REST API (`127.0.0.1:4731`) + `Process` (`curl -sN /v1/events`) for real-time SSE triggers + `IpcHandler` (`plugin:kura`) for Niri keybindings.
- `BarWidget.qml`: Bar capsule showing sync state icon, active upload count/progress, tooltip, left-click panel toggle, and right-click context menu.
- `Panel.qml`: Interactive popup panel with active upload progress bars, targets summary, retries/errors, recent activity, and action buttons (`Sync`, `Pause/Resume`, `Flush Retries`).
- `Settings.qml`: Plugin settings editor (`apiUrl`, `pollInterval`, `showUploadCount`).

## Global Constraints
- Must use Noctalia v5.6+ QML imports (`QtQuick`, `QtQuick.Layouts`, `Quickshell`, `Quickshell.Io`, `qs.Commons`, `qs.Services.UI`, `qs.Widgets`).
- Must use standard Noctalia widgets (`NIcon`, `NText`, `NIconButton`, `NPopupContextMenu`) and theme tokens (`Style.*`, `Color.*`).
- Never hardcode secrets; connect only to local `apiUrl` (default `http://127.0.0.1:4731`).

---

### Task 1: Manifest & Main State Service (`manifest.json`, `Main.qml`) — Parallel
### Task 2: Bar Widget (`BarWidget.qml`) — Parallel
### Task 3: Popup Panel (`Panel.qml`) — Parallel
### Task 4: Settings Page (`Settings.qml`) — Parallel
### Task 5: Install & Verify (`~/.config/noctalia/plugins/kura`, `plugins.json`, QML syntax check)
