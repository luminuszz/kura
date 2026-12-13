--!nonstrict
-- Kura Sync Bar Widget for Noctalia v5.6+ (3D-rigged Kitsune + Mini UI)

local status = noctalia.state.get("kura.status") or {
  online = false,
  state = "offline",
  paused = false,
  active_uploads = 0,
  queued_retries = 0,
  error_count = 0,
  total_files = 0,
  total_bytes = 0,
}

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

local function isSyncing()
  if not status or not status.online then return false end
  local active = tonumber(status.active_uploads) or 0
  return status.state == "syncing" or active > 0
end

local function render()
  local online = status and status.online == true
  local state = (status and status.state) or "offline"
  local paused = (status and status.paused == true) or state == "paused"
  local active = tonumber(status and status.active_uploads) or 0
  local retries = tonumber(status and status.queued_retries) or 0
  local errors = tonumber(status and status.error_count) or 0
  local files = tonumber(status and status.total_files) or 0
  local bytes = tonumber(status and status.total_bytes) or 0

  if not online then
    barWidget.setImage("icons/fox-offline.png")
    barWidget.setText("Off")
    barWidget.setColor("on_surface_variant")
    barWidget.setTooltip("Kura Sync: Offline\nLeft-click: Open Kura mini UI\nRun: kura service start")
    return
  end

  local stateLabel = "Sleeping (idle)"
  if errors > 0 or retries > 0 then
    barWidget.setImage("icons/fox-offline.png")
    barWidget.setText("!" .. tostring(errors > 0 and errors or retries))
    barWidget.setColor("error")
    stateLabel = "Error / Retry"
  elseif paused then
    barWidget.setImage("icons/fox-sleeping.png", 34)
    barWidget.setText("Paused")
    barWidget.setColor("tertiary")
    stateLabel = "Paused"
  elseif isSyncing() then
    local iconPath = animFrame == 1 and "icons/fox-running-1.png" or "icons/fox-running-2.png"
    barWidget.setImage(iconPath)
    barWidget.setText(tostring(active))
    barWidget.setColor("primary")
    stateLabel = "Howling (syncing)"
  else
    barWidget.setImage("icons/fox-sleeping.png", 34)
    barWidget.setText("")
    barWidget.setColor("on_surface")
    stateLabel = "Sleeping (idle)"
  end

  barWidget.setTooltip(string.format(
    "Kura Sync: %s\nFiles: %d (%s)\nActive uploads: %d | Retries: %d\nLeft-click: Open Kura mini UI | Right-click: Sync now",
    stateLabel,
    files,
    formatBytes(bytes),
    active,
    retries
  ))
end

function update()
  if isSyncing() then
    animFrame = (animFrame == 1) and 2 or 1
    render()
  end
end

function onClick()
  noctalia.togglePanel("daviribeiro/kura:manager")
end

function onRightClick()
  noctalia.state.set("kura.command", { action = "sync", ts = os.time() })
end

noctalia.state.watch("kura.status", function(value)
  if type(value) == "table" then
    status = value
    render()
  end
end)

barWidget.setVisible(true)
noctalia.setUpdateInterval(350)
render()
