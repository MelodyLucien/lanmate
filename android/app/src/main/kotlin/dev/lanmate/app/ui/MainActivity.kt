package dev.lanmate.app.ui

import android.Manifest
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.os.PowerManager
import android.provider.Settings
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.core.content.ContextCompat
import dev.lanmate.app.core.PairingManager
import dev.lanmate.app.platform.ClipboardAccessibilityService
import dev.lanmate.app.service.LanMateService
import dev.lanmate.app.service.ServiceState
import kotlinx.coroutines.delay

class MainActivity : ComponentActivity() {

    /** 通知点击进来，等 onResume（有焦点）再写剪贴板。 */
    private var writePending = false

    private val notificationPermission =
        registerForActivityResult(ActivityResultContracts.RequestPermission()) { granted ->
            ServiceState.log(if (granted) "通知权限已授予" else "未授予通知权限：配对码与剪贴板提醒可能不可见")
        }

    private val allFilesPermission =
        registerForActivityResult(ActivityResultContracts.StartActivityForResult()) {
            if (hasAllFilesAccess()) {
                ServiceState.log("已获得所有文件访问权限")
            }
        }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        handleIntent(intent)
        setContent { LanMateScreen() }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handleIntent(intent)
    }

    private fun handleIntent(intent: Intent?) {
        if (intent?.getBooleanExtra(EXTRA_WRITE_CLIPBOARD, false) == true) {
            writePending = true
        }
    }

    override fun onResume() {
        super.onResume()
        if (!writePending) {
            return
        }
        writePending = false
        val hub = ServiceState.hub
        val text = hub?.pendingFromPc
        if (hub == null || text == null) {
            Toast.makeText(this, "没有待写入的剪贴板内容", Toast.LENGTH_SHORT).show()
            return
        }
        val ok = hub.writeFromForeground(text)
        ServiceState.log(if (ok) "已把电脑发来的内容写入手机剪贴板" else "写入手机剪贴板失败")
        Toast.makeText(this, if (ok) "已写入手机剪贴板" else "写入失败", Toast.LENGTH_SHORT).show()
    }

    /** 前台 Activity 有焦点：读、写系统剪贴板都没有限制。 */
    private fun currentClipboard(): String? {
        val manager = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        return try {
            manager.primaryClip?.takeIf { it.itemCount > 0 }
                ?.getItemAt(0)?.coerceToText(this)?.toString()
        } catch (e: Exception) {
            null
        }
    }

    private fun sendClipboardNow() {
        val hub = ServiceState.hub
        if (hub == null || !hub.hasPeer) {
            Toast.makeText(this, "没有已连接的电脑（电脑端 lanmate clip 或 TUI 里按 b）", Toast.LENGTH_LONG).show()
            return
        }
        val text = currentClipboard()
        if (text.isNullOrEmpty()) {
            Toast.makeText(this, "手机剪贴板是空的", Toast.LENGTH_SHORT).show()
            return
        }
        if (hub.sendClipboard(text)) {
            ServiceState.log("已发送手机剪贴板给电脑：${text.take(30)}")
        } else {
            Toast.makeText(this, "发送失败：剪贴板通道已断开", Toast.LENGTH_SHORT).show()
        }
    }

    private fun hasAllFilesAccess(): Boolean =
        Build.VERSION.SDK_INT < 30 || Environment.isExternalStorageManager()

    private fun isIgnoringBatteryOptimizations(): Boolean {
        val pm = getSystemService(Context.POWER_SERVICE) as PowerManager
        return pm.isIgnoringBatteryOptimizations(packageName)
    }

    private fun openAllFilesSettings() {
        val intent = Intent(
            Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
            Uri.parse("package:$packageName"),
        )
        runCatching { allFilesPermission.launch(intent) }
            .onFailure { startActivity(Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION)) }
    }

    @Composable
    private fun LanMateScreen() {
        MaterialTheme {
            val running by ServiceState.running.collectAsState()
            val port by ServiceState.port.collectAsState()
            val deviceId by ServiceState.deviceId.collectAsState()
            val fingerprint by ServiceState.fingerprint.collectAsState()
            val pairing by ServiceState.pairing.collectAsState()
            val lockUntil by ServiceState.lockUntil.collectAsState()
            val devices by ServiceState.devices.collectAsState()
            val events by ServiceState.events.collectAsState()

            var now by remember { mutableLongStateOf(System.currentTimeMillis()) }
            LaunchedEffect(Unit) {
                while (true) {
                    now = System.currentTimeMillis()
                    delay(1000)
                }
            }

            Column(
                modifier = Modifier
                    .fillMaxSize()
                    .verticalScroll(rememberScrollState())
                    .padding(16.dp),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Text("LanMate", style = MaterialTheme.typography.headlineMedium, fontWeight = FontWeight.Bold)

                if (!running) {
                    Card(Modifier.fillMaxWidth()) {
                        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                            Text("服务未运行", style = MaterialTheme.typography.titleMedium)
                            Text(
                                "启动后手机会在局域网里广播自己，电脑端用 lanmate 扫描连接。",
                                style = MaterialTheme.typography.bodyMedium,
                            )
                            Button(onClick = {
                                ContextCompat.startForegroundService(this@MainActivity, LanMateService.startIntent(this@MainActivity))
                            }) { Text("启动服务") }
                        }
                    }
                } else {
                    StatusCard(port, deviceId, fingerprint)
                    PairingCard(pairing, lockUntil, now)
                    FtpCard()
                    if (devices.isNotEmpty()) {
                        DevicesCard(devices)
                    }
                    ClipboardCard()
                }

                PermissionCards()

                Card(Modifier.fillMaxWidth()) {
                    Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                        Text("事件", style = MaterialTheme.typography.titleMedium)
                        if (events.isEmpty()) {
                            Text("暂无", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.outline)
                        }
                        events.asReversed().forEach { line ->
                            Text(line, style = MaterialTheme.typography.bodySmall, fontFamily = FontFamily.Monospace, fontSize = 11.sp)
                        }
                    }
                }

                if (running) {
                    OutlinedButton(onClick = {
                        startService(LanMateService.stopIntent(this@MainActivity))
                    }) { Text("停止服务") }
                }
                Spacer(Modifier.height(24.dp))
            }
        }
    }

    @Composable
    private fun StatusCard(port: Int, deviceId: String, fingerprint: String) {
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Text("本机", style = MaterialTheme.typography.titleMedium)
                Text("名称：${android.os.Build.MODEL}", style = MaterialTheme.typography.bodyMedium)
                Text("SSH 端口：$port", style = MaterialTheme.typography.bodyMedium)
                Text(
                    "设备 ID：${deviceId.take(16)}…",
                    style = MaterialTheme.typography.bodySmall,
                    fontFamily = FontFamily.Monospace,
                )
                Text(
                    "指纹：$fingerprint",
                    style = MaterialTheme.typography.bodySmall,
                    fontFamily = FontFamily.Monospace,
                )
            }
        }
    }

    @Composable
    private fun PairingCard(pairing: PairingManager.State?, lockUntil: Long, now: Long) {
        val lockedFor = (lockUntil - now).coerceAtLeast(0)
        if (pairing != null) {
            val secondsLeft = ((pairing.expiresAt - now) / 1000).coerceAtLeast(0)
            Card(Modifier.fillMaxWidth()) {
                Column(Modifier.padding(16.dp), horizontalAlignment = Alignment.CenterHorizontally) {
                    Text("电脑「${pairing.deviceName}」请求配对", style = MaterialTheme.typography.titleMedium)
                    Text(
                        pairing.code,
                        fontSize = 42.sp,
                        fontWeight = FontWeight.Bold,
                        fontFamily = FontFamily.Monospace,
                        letterSpacing = 6.sp,
                    )
                    Text(
                        "在电脑端输入此配对码 · ${secondsLeft}s 后失效",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.primary,
                    )
                    TextButton(onClick = {
                        startService(Intent(this@MainActivity, LanMateService::class.java).setAction(LanMateService.ACTION_CANCEL_PAIRING))
                    }) { Text("取消配对") }
                }
            }
        }
        if (lockedFor > 0) {
            Card(Modifier.fillMaxWidth()) {
                Text(
                    text = "配对已锁定：连续输错 3 次。\n${lockedFor / 1000}s 后可重试。",
                    modifier = Modifier.padding(16.dp),
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.error,
                )
            }
        }
    }

    @Composable
    private fun DevicesCard(devices: List<dev.lanmate.app.core.TrustStore.PairedDevice>) {
        var revoke by remember { mutableStateOf<dev.lanmate.app.core.TrustStore.PairedDevice?>(null) }
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("已配对的电脑", style = MaterialTheme.typography.titleMedium)
                devices.forEach { device ->
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Column(Modifier.weight(1f)) {
                            Text(device.name, style = MaterialTheme.typography.bodyLarge)
                            Text(
                                "配对于 ${java.text.SimpleDateFormat("yyyy-MM-dd", java.util.Locale.US).format(java.util.Date(device.pairedAt))}",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.outline,
                            )
                        }
                        TextButton(onClick = { revoke = device }) { Text("撤销") }
                    }
                    HorizontalDivider()
                }
            }
        }
        revoke?.let { device ->
            AlertDialog(
                onDismissRequest = { revoke = null },
                title = { Text("撤销信任？") },
                text = { Text("「${device.name}」之后连接本机需要重新配对。") },
                confirmButton = {
                    TextButton(onClick = {
                        ServiceState.trustStore?.remove(device.id)
                        ServiceState.log("已撤销「${device.name}」的信任")
                        revoke = null
                    }) { Text("撤销") }
                },
                dismissButton = { TextButton(onClick = { revoke = null }) { Text("算了") } },
            )
        }
    }

    @Composable
    private fun FtpCard() {
        val ftp by ServiceState.ftp.collectAsState()
        val allFiles = hasAllFilesAccess()
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("FTP 共享", style = MaterialTheme.typography.titleMedium)
                val share = ftp
                if (share == null) {
                    Text(
                        if (allFiles) "在电脑的资源管理器地址栏输入 ftp 地址，图形化管理手机文件与互传。"
                        else "需要先授予「所有文件访问」权限。",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.outline,
                    )
                    Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                        Button(
                            onClick = {
                                startService(Intent(this@MainActivity, LanMateService::class.java).setAction(LanMateService.ACTION_FTP_START))
                            },
                            enabled = allFiles,
                        ) { Text("开启 FTP 共享") }
                    }
                } else {
                    Text(
                        "在电脑资源管理器地址栏输入：",
                        style = MaterialTheme.typography.bodySmall,
                    )
                    Text(
                        share.address,
                        style = MaterialTheme.typography.titleLarge,
                        fontFamily = FontFamily.Monospace,
                        fontWeight = FontWeight.Bold,
                    )
                    Text("用户名 lanmate　访问码：", style = MaterialTheme.typography.bodyMedium)
                    Text(
                        share.accessCode,
                        fontSize = 30.sp,
                        fontWeight = FontWeight.Bold,
                        fontFamily = FontFamily.Monospace,
                        letterSpacing = 4.sp,
                        color = MaterialTheme.colorScheme.primary,
                    )
                    Text(
                        "访问码每次开启都会更换。关闭后立即失效。\n注意：FTP 是明文协议，敏感文件请用 lanmate cp。",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.outline,
                    )
                    OutlinedButton(onClick = {
                        startService(Intent(this@MainActivity, LanMateService::class.java).setAction(LanMateService.ACTION_FTP_STOP))
                    }) { Text("关闭共享") }
                }
            }
        }
    }

    @Composable
    private fun ClipboardCard() {
        val a11y = ServiceState.accessibilityConnected
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("剪贴板同步", style = MaterialTheme.typography.titleMedium)
                Text(
                    if (a11y) "无障碍已启用：手机剪贴板变化会自动发给电脑"
                    else "开启无障碍服务后，手机剪贴板会自动同步给电脑",
                    style = MaterialTheme.typography.bodySmall,
                )
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    Button(onClick = ::sendClipboardNow) { Text("发送剪贴板") }
                    if (!a11y) {
                        AssistChip(onClick = {
                            runCatching { startActivity(Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS)) }
                        }, label = { Text("开启无障碍") })
                    }
                }
            }
        }
    }

    @Composable
    private fun PermissionCards() {
        var requestedNotifications by remember { mutableStateOf(false) }
        LaunchedEffect(Unit) {
            if (Build.VERSION.SDK_INT >= 33) {
                requestedNotifications = true
                notificationPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
        }

        if (!hasAllFilesAccess()) {
            PermissionCard(
                title = "所有文件访问",
                body = "电脑端文件传输需要读写手机存储（/sdcard）。",
                button = "去授权",
                onClick = ::openAllFilesSettings,
            )
        }
        if (!isIgnoringBatteryOptimizations()) {
            PermissionCard(
                title = "忽略电池优化",
                body = "避免后台服务被系统提前杀死。",
                button = "去设置",
                onClick = {
                    runCatching {
                        startActivity(
                            Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
                                Uri.parse("package:$packageName")),
                        )
                    }
                },
            )
        }
        if (!ClipboardAccessibilityService.isEnabled(this)) {
            PermissionCard(
                title = "无障碍服务（剪贴板）",
                body = "启用「LanMate 剪贴板」后，手机剪贴板变化自动同步给电脑（Android 10+ 的官方绕行方案）。",
                button = "去开启",
                onClick = {
                    runCatching { startActivity(Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS)) }
                },
            )
        }
    }

    @Composable
    private fun PermissionCard(title: String, body: String, button: String, onClick: () -> Unit) {
        Card(Modifier.fillMaxWidth()) {
            Row(
                Modifier.padding(12.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Column(Modifier.weight(1f)) {
                    Text(title, style = MaterialTheme.typography.titleSmall)
                    Text(body, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.outline)
                }
                Spacer(Modifier.width(8.dp))
                OutlinedButton(onClick = onClick) { Text(button) }
            }
        }
    }

    companion object {
        const val EXTRA_WRITE_CLIPBOARD = "dev.lanmate.app.WRITE_CLIPBOARD"
    }
}
