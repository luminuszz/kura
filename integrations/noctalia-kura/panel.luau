--!nonstrict
-- Kura Sync Mini UI Panel for Noctalia v5.6+ (plugin_api = 43)

local closeButton = true
local status = { online = false }

local function formatBytes(bytes)
  local b = tonumber(bytes) or 0
  if b <= 0 then
    return "0 B"
  end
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

local function sendCommand(action, extra)
  local cmd = { action = action, ts = os.time() }
  if type(extra) == "table" then
    for k, v in pairs(extra) do
      cmd[k] = v
    end
  end
  noctalia.state.set("kura.command", cmd)
end

local function getBadgeInfo()
  if status.online ~= true then
    return "OFFLINE", "on_surface_variant", "surface_container/0.6"
  end
  local st = string.lower(tostring(status.state or "idle"))
  local active = tonumber(status.active_uploads) or 0
  local isPaused = (status.paused == true) or (st == "paused")
  local errors = tonumber(status.error_count) or 0
  local retries = tonumber(status.queued_retries) or 0
  local hasLastError = type(status.last_error) == "string" and status.last_error ~= ""

  if st == "syncing" or active > 0 then
    return "SYNCING", "primary", "primary/0.15"
  elseif isPaused then
    return "PAUSED", "tertiary", "tertiary/0.15"
  elseif errors > 0 or retries > 0 or hasLastError then
    return "ERROR", "error", "error/0.15"
  end
  return "SLEEPING", "on_surface_variant", "surface_container/0.6"
end

local function statCell(label, value)
  return ui.column({ gap = 1, flexGrow = 1 }, {
    ui.label({ text = label, color = "on_surface_variant", fontSize = 11 }),
    ui.label({ text = tostring(value), fontWeight = "bold", fontSize = 13 }),
  })
end

local function progressBar(percent)
  local pct = math.max(0, math.min(100, tonumber(percent) or 0))
  local barParts = {}
  if pct > 0 then
    table.insert(barParts, ui.column({
      flexGrow = pct,
      height = 6,
      radius = 3,
      fill = "primary",
    }, {}))
  end
  if pct < 100 then
    table.insert(barParts, ui.column({
      flexGrow = 100 - pct,
      height = 6,
    }, {}))
  end
  return ui.row({
    height = 6,
    radius = 3,
    fill = "surface_container/0.8",
    gap = 0,
  }, barParts)
end

local function activeUploadsSection()
  local transfers = status.transfers or status.active_transfers or {}
  local children = {
    ui.label({
      text = string.format("Active Uploads (%d)", #transfers),
      fontWeight = "bold",
      fontSize = 13,
    }),
  }

  if #transfers == 0 then
    table.insert(children, ui.label({
      text = "No active transfers",
      color = "on_surface_variant",
      fontSize = 12,
    }))
    return ui.column({ gap = 6 }, children)
  end

  for _, item in ipairs(transfers) do
    local pct = math.max(0, math.min(100, tonumber(item.percent) or 0))
    local transferred = formatBytes(item.bytes_transferred)
    local total = formatBytes(item.total_bytes)
    local speed = formatBytes(item.speed_bps) .. "/s"

    table.insert(children, ui.column({
      gap = 6,
      padding = 10,
      radius = 8,
      fill = "surface_container/0.35",
    }, {
      ui.row({ align = "center", justify = "space_between", gap = 8 }, {
        ui.label({
          text = tostring(item.rel_path or ""),
          fontSize = 12,
          fontWeight = "bold",
          wrap = true,
          flexGrow = 1,
        }),
        ui.label({
          text = string.format("%d%%", math.floor(pct + 0.5)),
          fontSize = 12,
          fontWeight = "bold",
          color = "primary",
        }),
      }),
      progressBar(pct),
      ui.row({ align = "center", justify = "space_between", gap = 8 }, {
        ui.label({
          text = transferred .. " / " .. total,
          fontSize = 11,
          color = "on_surface_variant",
          flexGrow = 1,
        }),
        ui.label({
          text = speed,
          fontSize = 11,
          color = "on_surface_variant",
        }),
      }),
    }))
  end

  return ui.column({ gap = 6 }, children)
end

local function targetsSection(isOnline)
  local targets = status.targets or {}
  local children = {
    ui.label({
      text = string.format("Targets (%d)", #targets),
      fontWeight = "bold",
      fontSize = 13,
    }),
  }

  if #targets == 0 then
    table.insert(children, ui.label({
      text = "No sync targets configured",
      color = "on_surface_variant",
      fontSize = 12,
    }))
    return ui.column({ gap = 6 }, children)
  end

  for _, t in ipairs(targets) do
    local targetName = tostring(t.name or "")
    local bucket = tostring(t.bucket or "")
    local fileCount = tonumber(t.file_count) or 0
    local totalBytes = formatBytes(t.total_bytes)
    local stateText = (t.paused == true) and "PAUSED" or string.upper(tostring(t.state or "idle"))
    if stateText == "" then
      stateText = "IDLE"
    end
    local stateColor = "on_surface_variant"
    if stateText == "SYNCING" then
      stateColor = "primary"
    elseif stateText == "PAUSED" then
      stateColor = "tertiary"
    elseif stateText == "ERROR" then
      stateColor = "error"
    end

    local cardChildren = {
      ui.row({ align = "center", justify = "space_between", gap = 8 }, {
        ui.column({ gap = 1, flexGrow = 1 }, {
          ui.label({ text = targetName, fontWeight = "bold", fontSize = 13 }),
          ui.label({
            text = bucket,
            color = "on_surface_variant",
            fontSize = 11,
            visible = bucket ~= "",
          }),
        }),
        ui.label({
          text = stateText,
          fontSize = 10,
          fontWeight = "bold",
          color = stateColor,
        }),
        ui.button({
          glyph = "refresh",
          variant = "ghost",
          enabled = isOnline,
          onClick = function()
            sendCommand("sync", { target = targetName })
          end,
        }),
      }),
      ui.label({
        text = string.format("%d files • %s", fileCount, totalBytes),
        color = "on_surface_variant",
        fontSize = 11,
      }),
    }

    if type(t.last_error) == "string" and t.last_error ~= "" then
      table.insert(cardChildren, ui.label({
        text = t.last_error,
        color = "error",
        fontSize = 11,
        wrap = true,
      }))
    end

    table.insert(children, ui.column({
      gap = 4,
      padding = 10,
      radius = 8,
      fill = "surface_container/0.35",
    }, cardChildren))
  end

  return ui.column({ gap = 6 }, children)
end

local function retriesSection()
  local retries = status.retries or {}
  if #retries == 0 then
    return nil
  end

  local children = {
    ui.label({
      text = string.format("Retries / Errors (%d)", #retries),
      fontWeight = "bold",
      fontSize = 13,
      color = "error",
    }),
  }

  for _, r in ipairs(retries) do
    local attempts = tonumber(r.Attempts) or 0
    local lastError = tostring(r.LastError or "")
    local cardChildren = {
      ui.row({ align = "center", justify = "space_between", gap = 8 }, {
        ui.label({
          text = tostring(r.RelPath or ""),
          fontSize = 12,
          fontWeight = "bold",
          wrap = true,
          flexGrow = 1,
        }),
        ui.label({
          text = string.format("Attempts: %d", attempts),
          fontSize = 11,
          color = "error",
        }),
      }),
    }
    if lastError ~= "" then
      table.insert(cardChildren, ui.label({
        text = lastError,
        fontSize = 11,
        color = "error",
        wrap = true,
      }))
    end

    table.insert(children, ui.column({
      gap = 4,
      padding = 10,
      radius = 8,
      fill = "error/0.10",
    }, cardChildren))
  end

  return ui.column({ gap = 6 }, children)
end

local function activityStatusColor(actStatus)
  local s = string.lower(actStatus)
  if s == "error" or s == "failed" then
    return "error"
  elseif s == "ok" or s == "done" or s == "synced" or s == "uploaded" or s == "success" then
    return "primary"
  end
  return "on_surface_variant"
end

local function recentActivitySection()
  local raw = status.recent or status.recent_activity or {}
  local maxItems = math.min(#raw, 6)
  local children = {
    ui.label({
      text = "Recent Activity",
      fontWeight = "bold",
      fontSize = 13,
    }),
  }

  if maxItems == 0 then
    table.insert(children, ui.label({
      text = "No recent activity",
      color = "on_surface_variant",
      fontSize = 12,
    }))
    return ui.column({ gap = 6 }, children)
  end

  for i = 1, maxItems do
    local act = raw[i]
    local actStatus = tostring(act.Status or "")
    table.insert(children, ui.row({
      align = "center",
      justify = "space_between",
      gap = 8,
      padding = 8,
      radius = 6,
      fill = "surface_container/0.35",
    }, {
      ui.label({
        text = tostring(act.RelPath or ""),
        fontSize = 12,
        wrap = true,
        flexGrow = 1,
      }),
      ui.label({
        text = actStatus,
        fontSize = 11,
        fontWeight = "bold",
        color = activityStatusColor(actStatus),
      }),
      ui.label({
        text = formatBytes(act.Size),
        fontSize = 11,
        color = "on_surface_variant",
      }),
    }))
  end

  return ui.column({ gap = 6 }, children)
end

local function render()
  local isOnline = status.online == true
  local isPaused = (status.paused == true) or (string.lower(tostring(status.state or "")) == "paused")
  local totalFiles = tonumber(status.total_files) or 0
  local totalBytes = formatBytes(status.total_bytes)
  local activeUploads = tonumber(status.active_uploads) or 0
  local queuedRetries = tonumber(status.queued_retries) or 0

  local badgeText, badgeColor, badgeFill = getBadgeInfo()

  local headerContent = {
    ui.glyph({ name = "cloud-upload", size = 20, color = badgeColor }),
    ui.label({ text = "Kura Sync", fontSize = 16, fontWeight = "bold", flexGrow = 1 }),
    ui.column({ paddingH = 8, paddingV = 3, radius = 6, fill = badgeFill }, {
      ui.label({ text = badgeText, fontSize = 10, fontWeight = "bold", color = badgeColor }),
    }),
  }
  if closeButton then
    table.insert(headerContent, ui.button({
      glyph = "close",
      variant = "ghost",
      onClick = function()
        panel.close()
      end,
    }))
  end

  local topChildren = {
    ui.row({ align = "center", gap = 8 }, headerContent),
    ui.row({ gap = 10, paddingH = 4 }, {
      statCell("Files", totalFiles),
      statCell("Size", totalBytes),
      statCell("Active", activeUploads),
      statCell("Retries", queuedRetries),
    }),
    ui.row({ gap = 8 }, {
      ui.button({
        text = "Sync Now",
        glyph = "refresh",
        variant = "primary",
        flexGrow = 1,
        enabled = isOnline,
        onClick = function()
          sendCommand("sync")
        end,
      }),
      ui.button({
        text = isPaused and "Resume" or "Pause",
        glyph = isPaused and "player-play" or "player-pause",
        variant = "outline",
        flexGrow = 1,
        enabled = isOnline,
        onClick = function()
          sendCommand("toggle_pause")
        end,
      }),
      ui.button({
        text = "Retry",
        glyph = "rotate-clockwise",
        variant = "outline",
        enabled = isOnline and queuedRetries > 0,
        onClick = function()
          sendCommand("flush_retries")
        end,
      }),
    }),
    ui.separator({}),
  }

  if not isOnline then
    table.insert(topChildren, ui.row({
      align = "center",
      gap = 10,
      padding = 12,
      radius = 8,
      fill = "surface_container/0.35",
    }, {
      ui.glyph({ name = "alert-triangle", size = 20, color = "error" }),
      ui.label({
        text = "Daemon offline — run: kura service start",
        fontSize = 12,
        fontWeight = "bold",
        color = "on_surface",
        wrap = true,
        flexGrow = 1,
      }),
    }))
    table.insert(topChildren, ui.column({ flexGrow = 1 }, {}))
  else
    local scrollItems = {}
    if type(status.last_error) == "string" and status.last_error ~= "" then
      table.insert(scrollItems, ui.row({
        align = "center",
        gap = 8,
        padding = 10,
        radius = 8,
        fill = "error/0.10",
      }, {
        ui.glyph({ name = "alert-triangle", size = 16, color = "error" }),
        ui.label({
          text = status.last_error,
          fontSize = 11,
          color = "error",
          wrap = true,
          flexGrow = 1,
        }),
      }))
    end

    table.insert(scrollItems, activeUploadsSection())
    table.insert(scrollItems, targetsSection(isOnline))

    local retriesSec = retriesSection()
    if retriesSec ~= nil then
      table.insert(scrollItems, retriesSec)
    end

    table.insert(scrollItems, recentActivitySection())

    table.insert(topChildren, ui.scroll({ flexGrow = 1, gap = 10 }, scrollItems))
  end

  panel.render(ui.column({ flexGrow = 1, gap = 10, padding = 10 }, topChildren))
end

function onOpen(_context)
  closeButton = noctalia.getSetting("shell.show_close_buttons") ~= false
  local current = noctalia.state.get("kura.status")
  if type(current) == "table" then
    status = current
  else
    status = { online = false }
  end
  render()
end

noctalia.state.watch("kura.status", function(value)
  if type(value) == "table" then
    status = value
  else
    status = { online = false }
  end
  render()
end)
