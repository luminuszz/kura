--!nonstrict
-- Kura Sync Headless Background Service for Noctalia v5.6+

local snapshot = {
  online = false,
  state = "offline",
  paused = false,
  active_uploads = 0,
  queued_retries = 0,
  error_count = 0,
  total_files = 0,
  total_bytes = 0,
  targets = {},
  active = {},
  recent = {},
  retries = {},
}

local function getApiUrl()
  local url = noctalia.getConfig("api_url")
  if type(url) == "string" and url ~= "" then
    return (url:gsub("/+$", ""))
  end
  return "http://127.0.0.1:4731"
end

local function urlEncode(str)
  return (tostring(str):gsub("([^%w%-_%.~])", function(c)
    return string.format("%%%02X", string.byte(c))
  end))
end

local hasBeenOnline = false
local lastNotifiedOffline = false
local lastNotifiedErrors = 0

local function notifyError(title, body)
  if type(noctalia.notifyError) == "function" then
    noctalia.notifyError(title, body)
  end
end

local function publish()
  noctalia.state.set("kura.status", snapshot)
end

local function markOffline()
  if hasBeenOnline and not lastNotifiedOffline then
    lastNotifiedOffline = true
    notifyError("Kura Sync", "Daemon offline — verifique kura.service")
  end
  snapshot.online = false
  snapshot.state = "offline"
  snapshot.paused = false
  snapshot.active_uploads = 0
  snapshot.active = {}
end

local function httpJson(method, path, onSuccess, onError)
  noctalia.http({
    url = getApiUrl() .. path,
    method = method,
    headers = { ["Accept"] = "application/json" },
  }, function(resp)
    if not resp or not resp.ok or (resp.status or 0) < 200 or (resp.status or 0) >= 300 then
      if onError then
        onError(resp and resp.status or 0)
      end
      return
    end

    local data = nil
    if type(resp.body) == "string" and resp.body ~= "" then
      local ok, decoded = pcall(function()
        return noctalia.json.decode(resp.body)
      end)
      if not ok then
        if onError then
          onError(resp.status)
        end
        return
      end
      data = decoded
    end

    if onSuccess then
      onSuccess(data)
    end
  end)
end

local function refreshAll()
  httpJson("GET", "/v1/status", function(data)
    if type(data) ~= "table" then
      markOffline()
      publish()
      return
    end
    hasBeenOnline = true
    lastNotifiedOffline = false
    snapshot.online = true
    snapshot.state = (type(data.state) == "string" and data.state ~= "") and data.state or "idle"
    snapshot.paused = if data.paused then true else false
    snapshot.active_uploads = tonumber(data.active_uploads) or 0
    snapshot.queued_retries = tonumber(data.queued_retries) or 0
    snapshot.error_count = tonumber(data.error_count) or 0
    snapshot.total_files = tonumber(data.total_files) or 0
    snapshot.total_bytes = tonumber(data.total_bytes) or 0
    local errCount = snapshot.error_count
    local retryCount = snapshot.queued_retries
    if errCount > 0 or retryCount > 0 then
      local totalProblems = errCount + retryCount
      if totalProblems > lastNotifiedErrors then
        lastNotifiedErrors = totalProblems
        notifyError(
          "Kura Sync",
          string.format("%d erro(s) / %d retry(s) pendente(s) no sync", errCount, retryCount)
        )
      end
    else
      lastNotifiedErrors = 0
    end
    publish()
  end, function()
    markOffline()
    publish()
  end)

  httpJson("GET", "/v1/targets", function(data)
    snapshot.targets = (type(data) == "table") and data or {}
    publish()
  end)

  httpJson("GET", "/v1/transfers", function(data)
    if type(data) == "table" then
      snapshot.active = (type(data.active) == "table") and data.active or {}
      snapshot.recent = (type(data.recent) == "table") and data.recent or {}
    else
      snapshot.active = {}
      snapshot.recent = {}
    end
    publish()
  end)

  httpJson("GET", "/v1/retries", function(data)
    snapshot.retries = (type(data) == "table") and data or {}
    publish()
  end)
end

noctalia.state.watch("kura.command", function(cmd)
  if type(cmd) ~= "table" then
    return
  end

  local action = cmd.action
  if action == "sync" then
    local path = "/v1/sync"
    if type(cmd.target) == "string" and cmd.target ~= "" then
      path = path .. "?target=" .. urlEncode(cmd.target)
    end
    httpJson("POST", path, function()
      refreshAll()
    end, function()
      refreshAll()
    end)
  elseif action == "toggle_pause" then
    local endpoint = snapshot.paused and "/v1/resume" or "/v1/pause"
    httpJson("POST", endpoint, function()
      refreshAll()
    end, function()
      refreshAll()
    end)
  elseif action == "flush_retries" then
    httpJson("POST", "/v1/retries/flush", function()
      refreshAll()
    end, function()
      refreshAll()
    end)
  elseif action == "refresh" then
    refreshAll()
  end
end)

function update()
  refreshAll()
end

local interval = tonumber(noctalia.getConfig("poll_interval")) or 1500
if interval < 500 then
  interval = 500
end
noctalia.setUpdateInterval(interval)

publish()
refreshAll()
