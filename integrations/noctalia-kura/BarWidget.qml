import QtQuick
import QtQuick.Layouts
import Quickshell
import qs.Commons
import qs.Services.UI
import qs.Widgets

Item {
    id: root

    property var pluginApi: null
    property ShellScreen screen
    property string widgetId: ""
    property string section: ""
    property int sectionWidgetIndex: -1
    property int sectionWidgetsCount: 0

    readonly property var mainInstance: pluginApi?.mainInstance ?? null
    readonly property var cfg: pluginApi?.pluginSettings || ({})
    readonly property var defaults: pluginApi?.manifest?.metadata?.defaultSettings || ({})
    readonly property bool showUploadCount: cfg.showUploadCount ?? defaults.showUploadCount ?? true

    readonly property string screenName: screen?.name ?? ""
    readonly property string barPosition: Settings.getBarPositionForScreen(screenName)
    readonly property bool isVertical: barPosition === "left" || barPosition === "right"
    readonly property real capsuleHeight: Style.getCapsuleHeightForScreen(screenName)

    readonly property bool daemonOnline: mainInstance?.daemonOnline ?? false
    readonly property string daemonState: mainInstance?.daemonState ?? "offline"
    readonly property bool paused: mainInstance?.paused ?? false
    readonly property int activeUploads: mainInstance?.activeUploads ?? 0
    readonly property int queuedRetries: mainInstance?.queuedRetries ?? 0
    readonly property int errorCount: mainInstance?.errorCount ?? 0
    readonly property real totalFiles: mainInstance?.totalFiles ?? 0
    readonly property real totalBytes: mainInstance?.totalBytes ?? 0

    readonly property bool hasIssues: daemonOnline && (errorCount > 0 || queuedRetries > 0)
    readonly property bool isSyncing: daemonOnline && (daemonState === "syncing" || activeUploads > 0)
    readonly property bool hasCountLabel: showUploadCount && daemonOnline && (activeUploads > 0 || queuedRetries > 0)

    property bool hovering: false
    property string tooltipDirection: BarService.getTooltipDirection()

    property string tooltipText: {
        if (!daemonOnline) {
            return "Kura: Offline";
        }

        var statusLine = "Kura: Idle";
        if (hasIssues) {
            var issues = [];
            if (errorCount > 0)
                issues.push(errorCount + (errorCount === 1 ? " error" : " errors"));
            if (queuedRetries > 0)
                issues.push(queuedRetries + (queuedRetries === 1 ? " retry" : " retries"));
            statusLine = "Kura: " + (paused ? "Paused" : (isSyncing ? "Syncing" : "Attention")) + " (" + issues.join(", ") + ")";
        } else if (paused) {
            statusLine = "Kura: Paused";
        } else if (isSyncing) {
            statusLine = activeUploads > 0
                ? "Kura: Syncing (" + activeUploads + (activeUploads === 1 ? " upload" : " uploads") + ")"
                : "Kura: Syncing";
        }

        var sizeText = (mainInstance && typeof mainInstance.formatBytes === "function")
            ? mainInstance.formatBytes(totalBytes)
            : (Math.round(totalBytes / 1024) + " KB");
        var statsLine = Math.round(totalFiles) + (totalFiles === 1 ? " file" : " files") + " • " + sizeText;

        return statusLine + "\n" + statsLine;
    }

    signal entered()
    signal exited()
    signal clicked()
    signal rightClicked()

    implicitWidth: visualCapsule.width
    implicitHeight: visualCapsule.height

    Rectangle {
        id: visualCapsule
        x: Style.pixelAlignCenter(parent.width, width)
        y: Style.pixelAlignCenter(parent.height, height)
        width: root.isVertical
            ? root.capsuleHeight
            : Math.max(root.capsuleHeight, contentLayout.implicitWidth + Style.marginS * 2)
        height: root.isVertical
            ? Math.max(root.capsuleHeight, contentLayout.implicitHeight + Style.marginS * 2)
            : root.capsuleHeight
        color: root.hovering ? Color.mHover : Style.capsuleColor
        border.color: Style.capsuleBorderColor
        border.width: Style.capsuleBorderWidth
        radius: Style.radiusM

        Behavior on color {
            ColorAnimation {
                duration: 150
            }
        }

        GridLayout {
            id: contentLayout
            anchors.centerIn: parent
            columns: root.isVertical ? 1 : 2
            columnSpacing: Style.marginXS
            rowSpacing: Style.marginXXS

            NIcon {
                id: statusIcon
                Layout.alignment: Qt.AlignCenter
                icon: {
                    if (!root.daemonOnline)
                        return "cloud-off";
                    if (root.hasIssues)
                        return "alert-triangle";
                    if (root.paused)
                        return "player-pause";
                    if (root.isSyncing)
                        return "cloud-upload";
                    return "cloud-check";
                }
                color: {
                    if (!root.daemonOnline)
                        return Color.mOnSurfaceVariant;
                    if (root.hasIssues)
                        return Color.mError;
                    if (root.paused)
                        return Color.mTertiary;
                    if (root.isSyncing)
                        return Color.mPrimary;
                    return Color.mOnSurface;
                }
            }

            NText {
                id: countText
                Layout.alignment: Qt.AlignCenter
                visible: root.hasCountLabel
                text: root.activeUploads > 0
                    ? String(root.activeUploads)
                    : ("!" + root.queuedRetries)
                pointSize: Style.fontSizeXS
                font.weight: Font.Medium
                color: root.activeUploads > 0 ? Color.mPrimary : Color.mError
            }
        }
    }

    NPopupContextMenu {
        id: contextMenu
        model: [
            {
                "label": "Sync Now",
                "action": "sync",
                "icon": "refresh",
                "enabled": root.daemonOnline
            },
            {
                "label": root.paused ? "Resume Sync" : "Pause Sync",
                "action": "togglePause",
                "icon": root.paused ? "player-play" : "player-pause",
                "enabled": root.daemonOnline
            },
            {
                "label": "Settings",
                "action": "settings",
                "icon": "settings"
            }
        ]

        onTriggered: action => {
            contextMenu.close();
            PanelService.closeContextMenu(root.screen);

            if (action === "sync") {
                if (root.mainInstance) {
                    if (typeof root.mainInstance.syncNow === "function")
                        root.mainInstance.syncNow();
                    else if (typeof root.mainInstance.triggerSync === "function")
                        root.mainInstance.triggerSync();
                }
            } else if (action === "togglePause") {
                if (root.mainInstance) {
                    if (root.paused) {
                        if (typeof root.mainInstance.resume === "function")
                            root.mainInstance.resume();
                        else if (typeof root.mainInstance.resumeSync === "function")
                            root.mainInstance.resumeSync();
                        else if (typeof root.mainInstance.togglePause === "function")
                            root.mainInstance.togglePause();
                    } else {
                        if (typeof root.mainInstance.pause === "function")
                            root.mainInstance.pause();
                        else if (typeof root.mainInstance.pauseSync === "function")
                            root.mainInstance.pauseSync();
                        else if (typeof root.mainInstance.togglePause === "function")
                            root.mainInstance.togglePause();
                    }
                }
            } else if (action === "settings") {
                if (root.pluginApi && root.pluginApi.manifest) {
                    BarService.openPluginSettings(root.screen, root.pluginApi.manifest);
                }
            }
        }
    }

    MouseArea {
        anchors.fill: parent
        hoverEnabled: true
        acceptedButtons: Qt.LeftButton | Qt.RightButton
        cursorShape: Qt.PointingHandCursor

        onEntered: {
            root.hovering = true;
            root.entered();
        }

        onExited: {
            root.hovering = false;
            root.exited();
        }

        onClicked: mouse => {
            if (mouse.button === Qt.LeftButton) {
                root.clicked();
                if (root.pluginApi) {
                    root.pluginApi.openPanel(root.screen, root);
                }
            } else if (mouse.button === Qt.RightButton) {
                root.rightClicked();
                PanelService.showContextMenu(contextMenu, root, root.screen);
            }
        }

        onPressAndHold: mouse => {
            if (mouse.button === Qt.RightButton) {
                root.rightClicked();
                PanelService.showContextMenu(contextMenu, root, root.screen);
            }
        }
    }
}
