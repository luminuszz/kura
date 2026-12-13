import QtQuick
import Quickshell
import Quickshell.Io

Item {
  id: root

  property var pluginApi: null

  // Settings
  readonly property string apiUrl: {
    const settings = pluginApi ? pluginApi.pluginSettings : null;
    const defaults = (pluginApi && pluginApi.manifest && pluginApi.manifest.metadata)
      ? pluginApi.manifest.metadata.defaultSettings
      : null;
    const raw = (settings && settings.apiUrl !== undefined && settings.apiUrl !== null && settings.apiUrl !== "")
      ? settings.apiUrl
      : ((defaults && defaults.apiUrl) ? defaults.apiUrl : "http://127.0.0.1:4731");
    return String(raw).replace(/\/+$/, "");
  }
  readonly property int pollInterval: {
    const settings = pluginApi ? pluginApi.pluginSettings : null;
    const defaults = (pluginApi && pluginApi.manifest && pluginApi.manifest.metadata)
      ? pluginApi.manifest.metadata.defaultSettings
      : null;
    const raw = (settings && settings.pollInterval !== undefined && settings.pollInterval !== null)
      ? settings.pollInterval
      : ((defaults && defaults.pollInterval !== undefined) ? defaults.pollInterval : 2000);
    return Math.max(500, Number(raw) || 2000);
  }
  readonly property bool showUploadCount: {
    const settings = pluginApi ? pluginApi.pluginSettings : null;
    const defaults = (pluginApi && pluginApi.manifest && pluginApi.manifest.metadata)
      ? pluginApi.manifest.metadata.defaultSettings
      : null;
    if (settings && settings.showUploadCount !== undefined && settings.showUploadCount !== null) {
      return Boolean(settings.showUploadCount);
    }
    if (defaults && defaults.showUploadCount !== undefined && defaults.showUploadCount !== null) {
      return Boolean(defaults.showUploadCount);
    }
    return true;
  }

  // Daemon state exposed to BarWidget.qml and Panel.qml
  property bool daemonOnline: false
  property string daemonState: "offline"
  property bool paused: false
  property int activeUploads: 0
  property int queuedRetries: 0
  property int errorCount: 0
  property real totalFiles: 0
  property real totalBytes: 0
  property var targets: []
  property var activeTransfers: []
  property var recentActivity: []
  property var retries: []
  property string lastError: ""

  onApiUrlChanged: {
    if (sseProcess.running) {
      sseProcess.running = false;
    }
    sseRestartTimer.restart();
    refreshAll();
  }

  function markOffline() {
    daemonOnline = false;
    daemonState = "offline";
    paused = false;
    activeUploads = 0;
    activeTransfers = [];
  }

  function sendRequest(method, path, onSuccess, onError) {
    const xhr = new XMLHttpRequest();
    xhr.open(method, apiUrl + path);
    xhr.onreadystatechange = function () {
      if (xhr.readyState !== XMLHttpRequest.DONE) {
        return;
      }
      if (xhr.status >= 200 && xhr.status < 300) {
        let parsed = null;
        if (xhr.responseText && xhr.responseText.trim().length > 0) {
          try {
            parsed = JSON.parse(xhr.responseText);
          } catch (e) {
            lastError = "Invalid JSON from " + path + ": " + e;
            if (onError) {
              onError(xhr.status, lastError);
            }
            return;
          }
        }
        if (onSuccess) {
          onSuccess(parsed);
        }
      } else {
        if (xhr.status === 0) {
          markOffline();
        } else {
          lastError = method + " " + path + " failed (" + xhr.status + ")";
        }
        if (onError) {
          onError(xhr.status, xhr.statusText || "");
        }
      }
    };
    xhr.send();
  }

  function refreshAll() {
    sendRequest("GET", "/v1/status", function (data) {
      daemonOnline = true;
      daemonState = (data && data.state) ? String(data.state) : "idle";
      paused = Boolean(data && data.paused);
      activeUploads = Number((data && data.active_uploads) || 0);
      queuedRetries = Number((data && data.queued_retries) || 0);
      errorCount = Number((data && data.error_count) || 0);
      totalFiles = Number((data && data.total_files) || 0);
      totalBytes = Number((data && data.total_bytes) || 0);
      lastError = "";
    }, null);

    sendRequest("GET", "/v1/targets", function (data) {
      targets = Array.isArray(data) ? data : [];
    }, null);

    sendRequest("GET", "/v1/transfers", function (data) {
      activeTransfers = (data && Array.isArray(data.active)) ? data.active : [];
      recentActivity = (data && Array.isArray(data.recent)) ? data.recent : [];
    }, null);

    sendRequest("GET", "/v1/retries", function (data) {
      retries = Array.isArray(data) ? data : [];
    }, null);
  }

  function togglePause() {
    const endpoint = paused ? "/v1/resume" : "/v1/pause";
    sendRequest("POST", endpoint, function () {
      refreshAll();
    }, null);
  }

  function triggerSync(targetName) {
    let path = "/v1/sync";
    if (targetName && String(targetName).trim().length > 0) {
      path += "?target=" + encodeURIComponent(String(targetName).trim());
    }
    sendRequest("POST", path, function () {
      refreshAll();
    }, null);
  }

  function flushRetries() {
    sendRequest("POST", "/v1/retries/flush", function () {
      refreshAll();
    }, null);
  }

  function formatBytes(bytes) {
    const n = Number(bytes);
    if (!isFinite(n) || n <= 0) {
      return "0 B";
    }
    const units = ["B", "KB", "MB", "GB", "TB", "PB"];
    const idx = Math.min(Math.floor(Math.log(n) / Math.log(1024)), units.length - 1);
    if (idx === 0) {
      return Math.round(n) + " B";
    }
    const value = n / Math.pow(1024, idx);
    return value.toFixed(1) + " " + units[idx];
  }

  Timer {
    id: pollTimer
    interval: root.pollInterval
    running: true
    repeat: true
    triggeredOnStart: true
    onTriggered: root.refreshAll()
  }

  Timer {
    id: sseRefreshDebounce
    interval: 250
    running: false
    repeat: false
    onTriggered: root.refreshAll()
  }

  Timer {
    id: sseRestartTimer
    interval: 5000
    running: false
    repeat: false
    onTriggered: {
      if (!sseProcess.running) {
        sseProcess.running = true;
      }
    }
  }

  Process {
    id: sseProcess
    command: ["curl", "-sN", root.apiUrl + "/v1/events"]
    running: true

    stdout: SplitParser {
      onRead: data => {
        if (data && data.indexOf("data:") === 0) {
          sseRefreshDebounce.restart();
        }
      }
    }

    onExited: (exitCode, exitStatus) => {
      sseRestartTimer.restart();
    }
  }

  IpcHandler {
    target: "plugin:kura"

    function sync() {
      root.triggerSync("");
    }

    function togglePause() {
      root.togglePause();
    }

    function flushRetries() {
      root.flushRetries();
    }

    function togglePanel() {
      if (!root.pluginApi) {
        return;
      }
      if (typeof root.pluginApi.withCurrentScreen === "function") {
        root.pluginApi.withCurrentScreen(screen => {
          if (typeof root.pluginApi.togglePanel === "function") {
            root.pluginApi.togglePanel(screen);
          } else if (typeof root.pluginApi.openPanel === "function") {
            root.pluginApi.openPanel(screen);
          }
        });
      } else if (typeof root.pluginApi.togglePanel === "function") {
        root.pluginApi.togglePanel(null);
      } else if (typeof root.pluginApi.openPanel === "function") {
        root.pluginApi.openPanel(null);
      }
    }
  }
}
