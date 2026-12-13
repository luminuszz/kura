--!nonstrict
-- Kura Sync Bar Widget for Noctalia v5.6+ (plugin_api = 43)

local isSyncing = false
local animFrame = 1

local function formatBytes(bytes)
  local b = tonumber(bytes) or 0
  if b <= 0 then return "0 B" end
  local units = { "B", "KB", "MB", "GB", "TB" }
  local idx = 1
  while b >= 1024 and idx < #units do
    b = b / 1024
    idx = idx + 1
  end
  if idx == 1 then
    return string.format("%d B", math.floor(b))
  end
  return string.format("%.1f %s", b, units[idx])
end

local function runningIcon(frame)
  if frame == 1 then
    return "icons/fox-running-1.svg"
  end
  return "icons/fox-running-2.svg"
end

local function applyStatus(status)
  if type(status) ~= "table" or not status.online then
    isSyncing = false
    animFrame = 1
    barWidget.setImage("icons/fox-offline.svg")
    barWidget.setText("Off")
    barWidget.setColor("on_surface_variant")
    barWidget.setTooltip("Kura Sync: Offline\nDaemon offline — run: kura service start\nLeft-click: Open Kura mini UI | Right-click: Sync now")
    return
  end

  local state = tostring(status.state or "idle")
  local isPaused = (status.paused == true) or (state == "paused")
  local active = tonumber(status.active_uploads) or 0
  local retries = tonumber(status.queued_retries) or 0
  local errors = tonumber(status.error_count) or 0
  local files = tonumber(status.total_files) or 0
  local bytes = tonumber(status.total_bytes) or 0

  local stateLabel
  if state == "syncing" or active > 0 then
    isSyncing = true
    barWidget.setImage(runningIcon(animFrame))
    barWidget.setText(tostring(active))
    barWidget.setColor("primary")
    stateLabel = "Running (syncing)"
  elseif isPaused then
    isSyncing = false
    animFrame = 1
    barWidget.setImage("icons/fox-sleeping.svg")
    barWidget.setText("Paused")
    barWidget.setColor("tertiary")
    stateLabel = "Sleeping (paused)"
  elseif errors > 0 or retries > 0 then
    isSyncing = false
    animFrame = 1
    barWidget.setImage("icons/fox-offline.svg")
    barWidget.setText("!" .. tostring(errors > 0 and errors or retries))
    barWidget.setColor("error")
    stateLabel = string.format("Alert (%s)", state)
  else
    isSyncing = false
    animFrame = 1
    barWidget.setImage("icons/fox-sleeping.svg")
    barWidget.setText("")
    barWidget.setColor("on_surface")
    stateLabel = "Sleeping (idle)"
  end

  local tooltip = string.format(
    "Kura Sync: %s\nFiles: %d (%s)\nActive uploads: %d | Retries: %d | Errors: %d\nLeft-click: Open Kura mini UI | Right-click: Sync now",
    stateLabel,
    files,
    formatBytes(bytes),
    active,
    retries,
    errors
  )
  barWidget.setTooltip(tooltip)
end

function update()
  if isSyncing then
    animFrame = if animFrame == 1 then 2 else 1
    barWidget.setImage(runningIcon(animFrame))
  end
end

function onClick()
  noctalia.togglePanel("daviribeiro/kura:manager")
end

function onRightClick()
  noctalia.state.set("kura.command", { action = "sync", ts = os.time() })
end

noctalia.setUpdateInterval(350)
noctalia.state.watch("kura.status", function(value)
  applyStatus(value)
end)
applyStatus(noctalia.state.get("kura.status"))
