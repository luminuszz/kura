import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import qs.Commons
import qs.Widgets

Item {
    id: root

    property var pluginApi: null

    readonly property var mainInstance: pluginApi?.mainInstance ?? null
    readonly property var geometryPlaceholder: panelContainer
    readonly property bool allowAttach: true

    property real contentPreferredWidth: 460 * Style.uiScaleRatio
    property real contentPreferredHeight: 540 * Style.uiScaleRatio

    readonly property bool isOnline: mainInstance?.daemonOnline ?? false
    readonly property bool isPaused: mainInstance?.paused ?? false
    readonly property string rawState: String(mainInstance?.daemonState ?? "").toLowerCase()
    readonly property int activeCount: mainInstance?.activeUploads ?? 0
    readonly property int errCount: mainInstance?.errorCount ?? 0
    readonly property int totalFilesCount: mainInstance?.totalFiles ?? 0
    readonly property real totalBytesCount: mainInstance?.totalBytes ?? 0
    readonly property string daemonLastError: mainInstance?.lastError ?? ""

    readonly property var transfersList: mainInstance?.activeTransfers ?? []
    readonly property var targetsList: mainInstance?.targets ?? []
    readonly property var retriesList: mainInstance?.retries ?? []
    readonly property var activityList: (mainInstance?.recentActivity ?? []).slice(0, 8)

    readonly property string statusLabel: {
        if (!isOnline)
            return "OFFLINE";
        if (isPaused || rawState === "paused")
            return "PAUSED";
        if (errCount > 0 || rawState === "error")
            return "ERROR";
        if (activeCount > 0 || rawState === "syncing")
            return "SYNCING";
        return "IDLE";
    }

    function fmtBytes(bytes) {
        if (mainInstance && typeof mainInstance.formatBytes === "function")
            return mainInstance.formatBytes(bytes ?? 0);
        var val = Number(bytes ?? 0);
        if (isNaN(val) || val <= 0)
            return "0 B";
        var units = ["B", "KB", "MB", "GB", "TB"];
        var idx = 0;
        while (val >= 1024 && idx < units.length - 1) {
            val /= 1024;
            idx++;
        }
        return (idx === 0 ? Math.round(val) : val.toFixed(1)) + " " + units[idx];
    }

    function statusColor(label) {
        switch (String(label ?? "").toUpperCase()) {
        case "SYNCING":
            return Color.mPrimary;
        case "PAUSED":
            return Color.mTertiary;
        case "ERROR":
            return Color.mError;
        case "OFFLINE":
            return Color.mOnSurfaceVariant;
        default:
            return Color.mSecondary;
        }
    }

    anchors.fill: parent

    Rectangle {
        id: panelContainer

        anchors.fill: parent
        color: Color.mSurface
        radius: Style.radiusL

        ColumnLayout {
            anchors {
                fill: parent
                margins: Style.marginL
            }
            spacing: Style.marginM

            // Header
            ColumnLayout {
                Layout.fillWidth: true
                spacing: Style.marginXS

                RowLayout {
                    Layout.fillWidth: true
                    spacing: Style.marginS

                    NText {
                        text: "Kura Sync"
                        pointSize: Style.fontSizeL
                        font.weight: Font.Bold
                        color: Color.mOnSurface
                    }

                    // Status pill
                    Rectangle {
                        implicitWidth: statusPillText.implicitWidth + Style.marginM
                        implicitHeight: statusPillText.implicitHeight + Style.marginXS
                        radius: Style.radiusS
                        color: Qt.alpha(root.statusColor(root.statusLabel), 0.16)
                        border.color: root.statusColor(root.statusLabel)
                        border.width: Style.borderS

                        NText {
                            id: statusPillText
                            anchors.centerIn: parent
                            text: root.statusLabel
                            pointSize: Style.fontSizeS
                            font.weight: Font.DemiBold
                            color: root.statusColor(root.statusLabel)
                        }
                    }

                    Item {
                        Layout.fillWidth: true
                    }

                    // Action chips
                    RowLayout {
                        spacing: Style.marginXS

                        // Sync button
                        Rectangle {
                            implicitWidth: syncRow.implicitWidth + Style.marginM
                            implicitHeight: 28 * Style.uiScaleRatio
                            radius: Style.radiusS
                            color: syncMouse.containsMouse && root.isOnline ? Qt.alpha(Color.mPrimary, 0.18) : Color.mSurfaceVariant
                            border.color: Color.mOutline
                            border.width: Style.borderS
                            opacity: root.isOnline ? 1.0 : 0.45

                            RowLayout {
                                id: syncRow
                                anchors.centerIn: parent
                                spacing: Style.marginXS

                                NIcon {
                                    icon: "refresh"
                                    pointSize: Style.fontSizeS
                                    color: Color.mOnSurface
                                }

                                NText {
                                    text: "Sync"
                                    pointSize: Style.fontSizeS
                                    font.weight: Font.Medium
                                    color: Color.mOnSurface
                                }
                            }

                            MouseArea {
                                id: syncMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                enabled: root.isOnline
                                cursorShape: enabled ? Qt.PointingHandCursor : Qt.ArrowCursor
                                onClicked: {
                                    if (root.mainInstance) {
                                        root.mainInstance.triggerSync("");
                                        root.mainInstance.refreshAll();
                                    }
                                }
                            }
                        }

                        // Pause / Resume button
                        Rectangle {
                            implicitWidth: pauseRow.implicitWidth + Style.marginM
                            implicitHeight: 28 * Style.uiScaleRatio
                            radius: Style.radiusS
                            color: pauseMouse.containsMouse && root.isOnline ? Qt.alpha(Color.mPrimary, 0.18) : Color.mSurfaceVariant
                            border.color: Color.mOutline
                            border.width: Style.borderS
                            opacity: root.isOnline ? 1.0 : 0.45

                            RowLayout {
                                id: pauseRow
                                anchors.centerIn: parent
                                spacing: Style.marginXS

                                NIcon {
                                    icon: root.isPaused ? "player-play" : "player-pause"
                                    pointSize: Style.fontSizeS
                                    color: Color.mOnSurface
                                }

                                NText {
                                    text: root.isPaused ? "Resume" : "Pause"
                                    pointSize: Style.fontSizeS
                                    font.weight: Font.Medium
                                    color: Color.mOnSurface
                                }
                            }

                            MouseArea {
                                id: pauseMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                enabled: root.isOnline
                                cursorShape: enabled ? Qt.PointingHandCursor : Qt.ArrowCursor
                                onClicked: root.mainInstance?.togglePause()
                            }
                        }

                        // Retry button (visible when retries exist)
                        Rectangle {
                            visible: root.retriesList.length > 0
                            implicitWidth: retryRow.implicitWidth + Style.marginM
                            implicitHeight: 28 * Style.uiScaleRatio
                            radius: Style.radiusS
                            color: retryMouse.containsMouse && root.isOnline ? Qt.alpha(Color.mError, 0.22) : Qt.alpha(Color.mError, 0.12)
                            border.color: Color.mError
                            border.width: Style.borderS
                            opacity: root.isOnline ? 1.0 : 0.45

                            RowLayout {
                                id: retryRow
                                anchors.centerIn: parent
                                spacing: Style.marginXS

                                NIcon {
                                    icon: "rotate-clockwise"
                                    pointSize: Style.fontSizeS
                                    color: Color.mError
                                }

                                NText {
                                    text: "Retry"
                                    pointSize: Style.fontSizeS
                                    font.weight: Font.Medium
                                    color: Color.mError
                                }
                            }

                            MouseArea {
                                id: retryMouse
                                anchors.fill: parent
                                hoverEnabled: true
                                enabled: root.isOnline && root.retriesList.length > 0
                                cursorShape: enabled ? Qt.PointingHandCursor : Qt.ArrowCursor
                                onClicked: root.mainInstance?.flushRetries()
                            }
                        }
                    }
                }

                // Summary line
                NText {
                    Layout.fillWidth: true
                    text: root.totalFilesCount + " files • " + root.fmtBytes(root.totalBytesCount) + " • " + root.activeCount + " active"
                    pointSize: Style.fontSizeS
                    color: Color.mOnSurfaceVariant
                }
            }

            // Offline banner
            Rectangle {
                Layout.fillWidth: true
                visible: !root.isOnline
                implicitHeight: offlineRow.implicitHeight + Style.marginM
                radius: Style.radiusM
                color: Qt.alpha(Color.mError, 0.12)
                border.color: Color.mError
                border.width: Style.borderS

                RowLayout {
                    id: offlineRow
                    anchors {
                        fill: parent
                        margins: Style.marginS
                    }
                    spacing: Style.marginS

                    NIcon {
                        icon: "cloud-off"
                        pointSize: Style.fontSizeM
                        color: Color.mError
                    }

                    NText {
                        Layout.fillWidth: true
                        text: "Daemon offline — run: kura service start"
                        pointSize: Style.fontSizeS
                        font.weight: Font.Medium
                        color: Color.mError
                        wrapMode: Text.WordWrap
                    }
                }
            }

            // Daemon last error banner (when online and error present)
            Rectangle {
                Layout.fillWidth: true
                visible: root.isOnline && root.daemonLastError !== ""
                implicitHeight: errBannerRow.implicitHeight + Style.marginM
                radius: Style.radiusM
                color: Qt.alpha(Color.mError, 0.10)
                border.color: Color.mError
                border.width: Style.borderS

                RowLayout {
                    id: errBannerRow
                    anchors {
                        fill: parent
                        margins: Style.marginS
                    }
                    spacing: Style.marginS

                    NIcon {
                        icon: "alert-triangle"
                        pointSize: Style.fontSizeM
                        color: Color.mError
                    }

                    NText {
                        Layout.fillWidth: true
                        text: root.daemonLastError
                        pointSize: Style.fontSizeS
                        color: Color.mError
                        wrapMode: Text.WordWrap
                    }
                }
            }

            NDivider {
                Layout.fillWidth: true
            }

            // Scrollable content
            Flickable {
                id: contentFlickable
                Layout.fillWidth: true
                Layout.fillHeight: true
                clip: true
                contentWidth: width
                contentHeight: contentColumn.implicitHeight
                boundsBehavior: Flickable.StopAtBounds

                ScrollBar.vertical: ScrollBar {
                    policy: ScrollBar.AsNeeded
                }

                ColumnLayout {
                    id: contentColumn
                    width: contentFlickable.width
                    spacing: Style.marginM

                    // 1. Active Uploads
                    ColumnLayout {
                        Layout.fillWidth: true
                        visible: root.transfersList.length > 0
                        spacing: Style.marginS

                        NText {
                            text: "Active Uploads (" + root.transfersList.length + ")"
                            pointSize: Style.fontSizeM
                            font.weight: Font.DemiBold
                            color: Color.mOnSurface
                        }

                        Repeater {
                            model: root.transfersList

                            delegate: Rectangle {
                                Layout.fillWidth: true
                                implicitHeight: transferCol.implicitHeight + Style.marginM
                                radius: Style.radiusM
                                color: Color.mSurfaceVariant
                                border.color: Color.mOutline
                                border.width: Style.borderS

                                readonly property real pct: Math.max(0, Math.min(100, Number(modelData?.percent ?? 0)))

                                ColumnLayout {
                                    id: transferCol
                                    anchors {
                                        fill: parent
                                        margins: Style.marginS
                                    }
                                    spacing: Style.marginXS

                                    RowLayout {
                                        Layout.fillWidth: true
                                        spacing: Style.marginS

                                        NText {
                                            Layout.fillWidth: true
                                            text: modelData?.rel_path ?? ""
                                            pointSize: Style.fontSizeS
                                            font.weight: Font.Medium
                                            color: Color.mOnSurface
                                            elide: Text.ElideMiddle
                                        }

                                        NText {
                                            text: Math.round(pct) + "%"
                                            pointSize: Style.fontSizeS
                                            font.weight: Font.DemiBold
                                            color: Color.mPrimary
                                        }
                                    }

                                    // Progress bar
                                    Rectangle {
                                        Layout.fillWidth: true
                                        height: 6 * Style.uiScaleRatio
                                        radius: height / 2
                                        color: Qt.alpha(Color.mOnSurface, 0.12)

                                        Rectangle {
                                            width: parent.width * (pct / 100.0)
                                            height: parent.height
                                            radius: parent.radius
                                            color: Color.mPrimary
                                        }
                                    }

                                    RowLayout {
                                        Layout.fillWidth: true
                                        spacing: Style.marginS

                                        NText {
                                            Layout.fillWidth: true
                                            text: root.fmtBytes(modelData?.bytes_transferred ?? 0) + " / " + root.fmtBytes(modelData?.total_bytes ?? 0)
                                            pointSize: Style.fontSizeS
                                            color: Color.mOnSurfaceVariant
                                        }

                                        NText {
                                            text: root.fmtBytes(modelData?.speed_bps ?? 0) + "/s"
                                            pointSize: Style.fontSizeS
                                            color: Color.mOnSurfaceVariant
                                        }
                                    }
                                }
                            }
                        }
                    }

                    // 2. Targets
                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: Style.marginS

                        NText {
                            text: "Targets"
                            pointSize: Style.fontSizeM
                            font.weight: Font.DemiBold
                            color: Color.mOnSurface
                        }

                        NText {
                            visible: root.targetsList.length === 0
                            text: "No sync targets configured"
                            pointSize: Style.fontSizeS
                            color: Color.mOnSurfaceVariant
                        }

                        Repeater {
                            model: root.targetsList

                            delegate: Rectangle {
                                Layout.fillWidth: true
                                implicitHeight: targetCol.implicitHeight + Style.marginM
                                radius: Style.radiusM
                                color: Color.mSurfaceVariant
                                border.color: Color.mOutline
                                border.width: Style.borderS

                                readonly property string targetStateLabel: {
                                    if (modelData?.paused)
                                        return "PAUSED";
                                    var st = String(modelData?.state ?? "idle").toUpperCase();
                                    return st !== "" ? st : "IDLE";
                                }

                                ColumnLayout {
                                    id: targetCol
                                    anchors {
                                        fill: parent
                                        margins: Style.marginS
                                    }
                                    spacing: Style.marginXS

                                    RowLayout {
                                        Layout.fillWidth: true
                                        spacing: Style.marginS

                                        NText {
                                            text: modelData?.name ?? ""
                                            pointSize: Style.fontSizeM
                                            font.weight: Font.DemiBold
                                            color: Color.mOnSurface
                                        }

                                        NText {
                                            Layout.fillWidth: true
                                            text: modelData?.bucket ?? ""
                                            pointSize: Style.fontSizeS
                                            color: Color.mOnSurfaceVariant
                                            elide: Text.ElideRight
                                        }

                                        Rectangle {
                                            implicitWidth: targetStateText.implicitWidth + Style.marginS
                                            implicitHeight: targetStateText.implicitHeight + Style.marginXS
                                            radius: Style.radiusS
                                            color: Qt.alpha(root.statusColor(targetStateLabel), 0.14)

                                            NText {
                                                id: targetStateText
                                                anchors.centerIn: parent
                                                text: targetStateLabel
                                                pointSize: Style.fontSizeS
                                                font.weight: Font.Medium
                                                color: root.statusColor(targetStateLabel)
                                            }
                                        }

                                        NIconButton {
                                            icon: "refresh"
                                            enabled: root.isOnline
                                            onClicked: root.mainInstance?.triggerSync(modelData?.name ?? "")
                                        }
                                    }

                                    NText {
                                        Layout.fillWidth: true
                                        text: (modelData?.file_count ?? 0) + " files • " + root.fmtBytes(modelData?.total_bytes ?? 0)
                                        pointSize: Style.fontSizeS
                                        color: Color.mOnSurfaceVariant
                                    }

                                    NText {
                                        Layout.fillWidth: true
                                        visible: (modelData?.last_error ?? "") !== ""
                                        text: modelData?.last_error ?? ""
                                        pointSize: Style.fontSizeS
                                        color: Color.mError
                                        wrapMode: Text.WordWrap
                                    }
                                }
                            }
                        }
                    }

                    // 3. Retries / Errors
                    ColumnLayout {
                        Layout.fillWidth: true
                        visible: root.retriesList.length > 0
                        spacing: Style.marginS

                        NText {
                            text: "Retries / Errors (" + root.retriesList.length + ")"
                            pointSize: Style.fontSizeM
                            font.weight: Font.DemiBold
                            color: Color.mError
                        }

                        Repeater {
                            model: root.retriesList

                            delegate: Rectangle {
                                Layout.fillWidth: true
                                implicitHeight: retryCol.implicitHeight + Style.marginM
                                radius: Style.radiusM
                                color: Qt.alpha(Color.mError, 0.08)
                                border.color: Color.mError
                                border.width: Style.borderS

                                ColumnLayout {
                                    id: retryCol
                                    anchors {
                                        fill: parent
                                        margins: Style.marginS
                                    }
                                    spacing: Style.marginXS

                                    RowLayout {
                                        Layout.fillWidth: true
                                        spacing: Style.marginS

                                        NText {
                                            Layout.fillWidth: true
                                            text: modelData?.RelPath ?? ""
                                            pointSize: Style.fontSizeS
                                            font.weight: Font.Medium
                                            color: Color.mOnSurface
                                            elide: Text.ElideMiddle
                                        }

                                        NText {
                                            text: "Attempts: " + (modelData?.Attempts ?? 0)
                                            pointSize: Style.fontSizeS
                                            color: Color.mError
                                        }
                                    }

                                    NText {
                                        Layout.fillWidth: true
                                        visible: (modelData?.LastError ?? "") !== ""
                                        text: modelData?.LastError ?? ""
                                        pointSize: Style.fontSizeS
                                        color: Color.mError
                                        wrapMode: Text.WordWrap
                                    }
                                }
                            }
                        }
                    }

                    // 4. Recent Activity
                    ColumnLayout {
                        Layout.fillWidth: true
                        spacing: Style.marginS

                        NText {
                            text: "Recent Activity"
                            pointSize: Style.fontSizeM
                            font.weight: Font.DemiBold
                            color: Color.mOnSurface
                        }

                        NText {
                            visible: root.activityList.length === 0
                            text: "No recent activity"
                            pointSize: Style.fontSizeS
                            color: Color.mOnSurfaceVariant
                        }

                        Repeater {
                            model: root.activityList

                            delegate: Rectangle {
                                Layout.fillWidth: true
                                implicitHeight: actRow.implicitHeight + Style.marginS
                                radius: Style.radiusS
                                color: Color.mSurfaceVariant

                                readonly property string actStatus: String(modelData?.Status ?? "")
                                readonly property color actStatusColor: {
                                    var s = actStatus.toLowerCase();
                                    if (s === "error" || s === "failed")
                                        return Color.mError;
                                    if (s === "ok" || s === "done" || s === "synced" || s === "uploaded" || s === "success")
                                        return Color.mPrimary;
                                    return Color.mOnSurfaceVariant;
                                }

                                RowLayout {
                                    id: actRow
                                    anchors {
                                        fill: parent
                                        margins: Style.marginS
                                    }
                                    spacing: Style.marginS

                                    NText {
                                        Layout.fillWidth: true
                                        text: modelData?.RelPath ?? ""
                                        pointSize: Style.fontSizeS
                                        color: Color.mOnSurface
                                        elide: Text.ElideMiddle
                                    }

                                    NText {
                                        text: actStatus
                                        pointSize: Style.fontSizeS
                                        font.weight: Font.Medium
                                        color: actStatusColor
                                    }

                                    NText {
                                        text: root.fmtBytes(modelData?.Size ?? 0)
                                        pointSize: Style.fontSizeS
                                        color: Color.mOnSurfaceVariant
                                    }
                                }
                            }
                        }
                    }
                }
            }
        }
    }
}
