import QtQuick
import QtQuick.Layouts
import qs.Commons
import qs.Widgets

ColumnLayout {
    id: root

    property var pluginApi: null

    property var cfg: pluginApi?.pluginSettings || ({})
    property var defaults: pluginApi?.manifest?.metadata?.defaultSettings || ({})

    property string editApiUrl: cfg.apiUrl ?? defaults.apiUrl ?? "http://127.0.0.1:4731"
    property int editPollInterval: cfg.pollInterval ?? defaults.pollInterval ?? 2000
    property bool editShowUploadCount: cfg.showUploadCount ?? defaults.showUploadCount ?? true

    spacing: Style.marginM

    function resetDefaults() {
        root.editApiUrl = root.defaults.apiUrl ?? "http://127.0.0.1:4731";
        root.editPollInterval = root.defaults.pollInterval ?? 2000;
        root.editShowUploadCount = root.defaults.showUploadCount ?? true;
    }

    function saveSettings() {
        if (!pluginApi) {
            Logger.e("Kura", "Cannot save settings: pluginApi is null");
            return;
        }
        if (!pluginApi.pluginSettings) {
            Logger.e("Kura", "Cannot save settings: pluginSettings is null");
            return;
        }

        const trimmedUrl = root.editApiUrl.trim();
        pluginApi.pluginSettings.apiUrl = trimmedUrl.length > 0
            ? trimmedUrl
            : (root.defaults.apiUrl ?? "http://127.0.0.1:4731");
        pluginApi.pluginSettings.pollInterval = root.editPollInterval;
        pluginApi.pluginSettings.showUploadCount = root.editShowUploadCount;
        pluginApi.saveSettings();

        if (pluginApi.mainInstance && typeof pluginApi.mainInstance.reloadSettings === "function") {
            pluginApi.mainInstance.reloadSettings();
        }
    }

    ListModel {
        id: pollIntervalModel

        ListElement {
            name: "1 Second"
            key: "1000"
        }
        ListElement {
            name: "2 Seconds"
            key: "2000"
        }
        ListElement {
            name: "5 Seconds"
            key: "5000"
        }
        ListElement {
            name: "10 Seconds"
            key: "10000"
        }
        ListElement {
            name: "30 Seconds"
            key: "30000"
        }
    }

    NTextInput {
        Layout.fillWidth: true
        label: root.pluginApi?.tr("settings.apiUrl.label") || "Daemon API URL"
        description: root.pluginApi?.tr("settings.apiUrl.description") || "Base URL of the local Kura HTTP daemon"
        placeholderText: "http://127.0.0.1:4731"
        text: root.editApiUrl
        onTextChanged: root.editApiUrl = text
    }

    ColumnLayout {
        Layout.fillWidth: true
        spacing: Style.marginS

        NLabel {
            label: root.pluginApi?.tr("settings.pollInterval.label") || "Poll Interval"
            description: root.pluginApi?.tr("settings.pollInterval.description") || "How often the widget polls the Kura daemon for status"
        }

        NComboBox {
            Layout.fillWidth: true
            model: pollIntervalModel
            currentKey: root.editPollInterval.toString()
            onSelected: function(key) {
                const parsed = parseInt(key, 10);
                if (!isNaN(parsed)) {
                    root.editPollInterval = parsed;
                }
            }
        }
    }

    NToggle {
        Layout.fillWidth: true
        label: root.pluginApi?.tr("settings.showUploadCount.label") || "Show Upload Count"
        description: root.pluginApi?.tr("settings.showUploadCount.description") || "Display the active or queued upload count in the bar widget"
        checked: root.editShowUploadCount
        onToggled: function(checked) {
            root.editShowUploadCount = checked;
        }
    }

    RowLayout {
        Layout.fillWidth: true
        spacing: Style.marginS

        Item {
            Layout.fillWidth: true
        }

        NButton {
            text: root.pluginApi?.tr("settings.resetDefaults") || "Reset Defaults"
            onClicked: root.resetDefaults()
        }

        NButton {
            text: root.pluginApi?.tr("settings.save") || "Save"
            onClicked: root.saveSettings()
        }
    }
}
