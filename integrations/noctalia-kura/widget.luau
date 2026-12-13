--!nonstrict
-- Kura Sync Bar Widget for Noctalia v5.6+

local currentState = "offline"
local isPaused = false

local function getApiUrl()
  local url = noctalia.getConfig("api_url")
  if type(url) == "string" and url ~= "" then
    return url
  end
  return "http://127.0.0.1:4731"
end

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

local function applyOffline()
  currentState = "offline"
  isPaused = false
  barWidget.setGlyph("cloud-off")
  barWidget.setGlyphColor("on_surface_variant")
  barWidget.setText("Off")
  barWidget.setColor("on_surface_variant")
  barWidget.setTooltip("Kura: Daemon offline\nRun: kura service start")
end

local function queryStatus()
  local apiUrl = getApiUrl()
  noctalia.http({
    url = apiUrl .. "/v1/status",
    method = "GET",
    headers = { ["Accept"] = "application/json" }
  }, function(resp)
    if not resp or not resp.ok or resp.status ~= 200 or not resp.body or resp.body == "" then
      applyOffline()
      return
    end

    local ok, data = pcall(function()
      return noctalia.json.decode(resp.body)
    end)
    if not ok or type(data) ~= "table" then
      applyOffline()
      return
    end

    currentState = data.state or "idle"
    isPaused = if data.paused then true else false
    local active = tonumber(data.active_uploads) or 0
    local retries = tonumber(data.queued_retries) or 0
    local errors = tonumber(data.error_count) or 0
    local files = tonumber(data.total_files) or 0
    local bytes = tonumber(data.total_bytes) or 0

    if errors > 0 or retries > 0 then
      barWidget.setGlyph("alert-triangle")
      barWidget.setGlyphColor("error")
      barWidget.setColor("error")
      barWidget.setText(string.format("!%d", errors > 0 and errors or retries))
    elseif isPaused or currentState == "paused" then
      barWidget.setGlyph("player-pause")
      barWidget.setGlyphColor("tertiary")
      barWidget.setColor("tertiary")
      barWidget.setText("Paused")
    elseif currentState == "syncing" or active > 0 then
      barWidget.setGlyph("cloud-upload")
      barWidget.setGlyphColor("primary")
      barWidget.setColor("primary")
      barWidget.setText(string.format("%d", active))
    else
      barWidget.setGlyph("cloud-check")
      barWidget.setGlyphColor("on_surface")
      barWidget.setColor("on_surface")
      barWidget.setText("")
    end

    local tooltip = string.format(
      "Kura Sync: %s\nFiles: %d (%s)\nActive uploads: %d | Retries: %d\nLeft-click: Sync now | Right-click: Pause/Resume",
      string.upper(currentState),
      files,
      formatBytes(bytes),
      active,
      retries
    )
    barWidget.setTooltip(tooltip)
  end)
end

function update()
  queryStatus()
end

function onClick()
  if currentState == "offline" then return end
  barWidget.setText("...")
  noctalia.http({
    url = getApiUrl() .. "/v1/sync",
    method = "POST"
  }, function()
    queryStatus()
  end)
end

function onRightClick()
  if currentState == "offline" then return end
  local endpoint = isPaused and "/v1/resume" or "/v1/pause"
  noctalia.http({
    url = getApiUrl() .. endpoint,
    method = "POST"
  }, function()
    queryStatus()
  end)
end

barWidget.setGlyph("cloud-upload")
barWidget.setText("...")
barWidget.setTooltip("Kura Sync: Connecting...")

local interval = tonumber(noctalia.getConfig("poll_interval")) or 2000
if interval < 500 then interval = 500 end
noctalia.setUpdateInterval(interval)
queryStatus()
