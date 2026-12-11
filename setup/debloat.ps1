# Windows debloat that is safe on any of our machines, workstations included:
# telemetry, ads, suggestions, AI features, and every autostart except an allowlist.
# Run elevated as the machine's user (HKCU is that user's). Safe to re-run.
#
#   powershell -ExecutionPolicy Bypass -File debloat.ps1      (log: C:\ProgramData\debloat.log)
#
# gaming-pc.ps1 dot-sources this file and adds the gaming-only parts.
# Autostarts are switched off, not uninstalled: Run entries and startup shortcuts
# are backed up to C:\ProgramData\debloat-backup, tasks are disabled, services set
# to Disabled. Undo by re-importing the .reg file / moving the shortcut back /
# Enable-ScheduledTask / Set-Service -StartupType Automatic.

$standalone = $MyInvocation.InvocationName -ne '.'
if ($standalone) {
    $ErrorActionPreference = 'Stop'
    Start-Transcript -Path C:\ProgramData\debloat.log -Append | Out-Null
    $failures = 0
}
function Step($what, [scriptblock]$do) {
    try { & $do; "ok   $what" } catch { $script:failures++; "FAIL $what : $($_.Exception.Message)" }
}
function Set-RegValue($path, $name, $value, $type = 'DWord') {
    if (!(Test-Path $path)) { New-Item $path -Force | Out-Null }
    New-ItemProperty $path -Name $name -Value $value -PropertyType $type -Force | Out-Null
}
$HKLMP = 'HKLM:\SOFTWARE\Policies\Microsoft'
$HKCUP = 'HKCU:\Software\Policies\Microsoft'

# What stays: LANdrop, and what the machine needs to work. Everything else that
# starts by itself is switched off.
$keepRun   = 'SecurityHealth', 'RtkAudUService'   # Defender tray (security alerts), Realtek audio jack handling
$keepTasks = 'LANdrop', 'GRW internet alert', 'CreateExplorerShellUnelevatedTask'
# Services: telemetry, remote shell, vendor survey/updater services.
$offServices = 'DiagTrack', 'dmwappushservice', 'WerSvc', 'sshd', 'HPPrintScanDoctorService', 'IJPLMSVC',
               'edgeupdate', 'edgeupdatem', 'GoogleUpdater*'
# Background programs of the switched-off autostarts, stopped now rather than at next logon.
$stopProcesses = 'Zaparoo', 'GalaxyClient', 'GalaxyClientService', 'GOG Galaxy Notifications Renderer', 'CurseForge',
                 'ollama', 'ollama app', 'nusb3mon', 'HPPrinterHealthMonitor', 'CrossDeviceResume'
$backup = 'C:\ProgramData\debloat-backup'

Step 'restore point' {
    Set-RegValue 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\SystemRestore' SystemRestorePointCreationFrequency 0
    Enable-ComputerRestore -Drive 'C:\'
    Checkpoint-Computer -Description 'before debloat' -RestorePointType MODIFY_SETTINGS
}

# --- Telemetry, ads, suggestions, AI ----------------------------------------
Step 'telemetry policies' {
    Set-RegValue "$HKLMP\Windows\DataCollection" AllowTelemetry 0
    Set-RegValue "$HKLMP\Windows\DataCollection" DoNotShowFeedbackNotifications 1
    Set-RegValue "$HKLMP\SQMClient\Windows" CEIPEnable 0
    Set-RegValue "$HKLMP\Windows\AppCompat" AITEnable 0
    Set-RegValue "$HKLMP\Windows\Windows Error Reporting" Disabled 1
    Set-RegValue 'HKCU:\Software\Microsoft\Siuf\Rules' NumberOfSIUFInPeriod 0
}
Step 'ads, tailored experiences, activity history, location' {
    Set-RegValue "$HKLMP\Windows\AdvertisingInfo" DisabledByGroupPolicy 1
    Set-RegValue 'HKCU:\Software\Microsoft\Windows\CurrentVersion\AdvertisingInfo' Enabled 0
    Set-RegValue "$HKCUP\Windows\CloudContent" DisableTailoredExperiencesWithDiagnosticData 1
    Set-RegValue "$HKLMP\Windows\CloudContent" DisableWindowsConsumerFeatures 1
    Set-RegValue "$HKLMP\Windows\CloudContent" DisableSoftLanding 1
    Set-RegValue "$HKLMP\Windows\System" EnableActivityFeed 0
    Set-RegValue "$HKLMP\Windows\System" PublishUserActivities 0
    Set-RegValue "$HKLMP\Windows\System" UploadUserActivities 0
    Set-RegValue "$HKLMP\Windows\LocationAndSensors" DisableLocation 1
    Set-RegValue 'HKCU:\Software\Microsoft\Windows\CurrentVersion\UserProfileEngagement' ScoobeSystemSettingEnabled 0
}
Step 'suggested and silently installed content off' {
    $cdm = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\ContentDeliveryManager'
    foreach ($n in 'ContentDeliveryAllowed','FeatureManagementEnabled','OemPreInstalledAppsEnabled','PreInstalledAppsEnabled',
                   'PreInstalledAppsEverEnabled','RotatingLockScreenEnabled','RotatingLockScreenOverlayEnabled',
                   'SilentInstalledAppsEnabled','SoftLandingEnabled','SystemPaneSuggestionsEnabled',
                   'SubscribedContent-310093Enabled','SubscribedContent-338387Enabled','SubscribedContent-338388Enabled',
                   'SubscribedContent-338389Enabled','SubscribedContent-338393Enabled','SubscribedContent-353694Enabled',
                   'SubscribedContent-353696Enabled','SubscribedContent-353698Enabled') { Set-RegValue $cdm $n 0 }
}
Step 'web search, Cortana, Copilot, Recall off' {
    Set-RegValue "$HKCUP\Windows\Explorer" DisableSearchBoxSuggestions 1
    Set-RegValue 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Search' BingSearchEnabled 0
    Set-RegValue "$HKLMP\Windows\Windows Search" AllowCortana 0
    Set-RegValue "$HKLMP\Windows\Windows Search" ConnectedSearchUseWeb 0
    Set-RegValue "$HKCUP\Windows\WindowsCopilot" TurnOffWindowsCopilot 1
    Set-RegValue "$HKLMP\Windows\WindowsCopilot" TurnOffWindowsCopilot 1
    Set-RegValue "$HKLMP\Windows\WindowsAI" DisableAIDataAnalysis 1
    Set-RegValue "$HKLMP\Windows\WindowsAI" AllowRecallEnablement 0
}
Step 'Edge: no telemetry, no background, no startup boost' {
    $e = "$HKLMP\Edge"
    Set-RegValue $e MetricsReportingEnabled 0; Set-RegValue $e PersonalizationReportingEnabled 0; Set-RegValue $e StartupBoostEnabled 0
    Set-RegValue $e BackgroundModeEnabled 0; Set-RegValue $e HideFirstRunExperience 1; Set-RegValue $e ShowRecommendationsEnabled 0
}
Step 'Phone Link / cross-device resume off' {
    Set-RegValue 'HKCU:\Software\Microsoft\Windows\CurrentVersion\CrossDeviceResume\Configuration' IsResumeAllowed 0
    Set-RegValue 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Mobility' CrossDeviceEnabled 0
}
Step 'Game Mode on, Game DVR/Game Bar background capture off' {
    Set-RegValue 'HKCU:\Software\Microsoft\GameBar' AutoGameModeEnabled 1
    Set-RegValue 'HKCU:\Software\Microsoft\GameBar' UseNexusForGameBarEnabled 0
    Set-RegValue 'HKCU:\System\GameConfigStore' GameDVR_Enabled 0
    Set-RegValue 'HKCU:\Software\Microsoft\Windows\CurrentVersion\GameDVR' AppCaptureEnabled 0
    Set-RegValue "$HKLMP\Windows\GameDVR" AllowGameDVR 0
}

# --- Autostarts ---------------------------------------------------------------
New-Item $backup -ItemType Directory -Force | Out-Null
$stamp = Get-Date -Format yyyyMMdd-HHmmss
foreach ($k in @{ HKCU = 'HKCU\Software\Microsoft\Windows\CurrentVersion\Run'
                  HKLM = 'HKLM\Software\Microsoft\Windows\CurrentVersion\Run'
                  HKLM32 = 'HKLM\Software\WOW6432Node\Microsoft\Windows\CurrentVersion\Run' }.GetEnumerator()) {
    $ps = 'Registry::' + $k.Value
    if (!(Test-Path $ps)) { continue }
    $drop = (Get-Item $ps).Property | Where-Object { $_ -notin $keepRun }
    if (!$drop) { continue }
    Step "Run ($($k.Key)): off $($drop -join ', ')" {
        reg.exe export $k.Value "$backup\run-$($k.Key)-$stamp.reg" /y | Out-Null
        if ($LASTEXITCODE) { throw "reg export failed" }
        foreach ($n in $drop) { Remove-ItemProperty $ps -Name $n }
    }
}
foreach ($dir in "$env:APPDATA\Microsoft\Windows\Start Menu\Programs\Startup",
                 "$env:ProgramData\Microsoft\Windows\Start Menu\Programs\StartUp") {
    Get-ChildItem $dir -File -ErrorAction SilentlyContinue | Where-Object Name -ne 'desktop.ini' | ForEach-Object {
        $f = $_; Step "startup folder: off $($f.Name)" { Move-Item $f.FullName "$backup\$stamp-$($f.Name)" -Force }
    }
}
Get-ScheduledTask | Where-Object { $_.TaskPath -notlike '\Microsoft\*' -and $_.State -ne 'Disabled' -and $_.TaskName -notin $keepTasks } |
    ForEach-Object { $t = $_; Step "task off: $($t.TaskPath)$($t.TaskName)" { Disable-ScheduledTask -TaskPath $t.TaskPath -TaskName $t.TaskName | Out-Null } }
foreach ($t in 'Application Experience\Microsoft Compatibility Appraiser','Application Experience\ProgramDataUpdater',
               'Application Experience\StartupAppTask','Application Experience\PcaPatchDbTask',
               'Customer Experience Improvement Program\Consolidator','Customer Experience Improvement Program\UsbCeip',
               'Autochk\Proxy','DiskDiagnostic\Microsoft-Windows-DiskDiagnosticDataCollector',
               'Feedback\Siuf\DmClient','Feedback\Siuf\DmClientOnScenarioDownload',
               'Windows Error Reporting\QueueReporting','Maps\MapsUpdateTask','Maps\MapsToastTask',
               'CloudExperienceHost\CreateObjectTask') {
    $path = '\Microsoft\Windows\' + (Split-Path $t) + '\'; $leaf = Split-Path $t -Leaf
    $task = Get-ScheduledTask -TaskPath $path -TaskName $leaf -ErrorAction SilentlyContinue
    if ($task -and $task.State -ne 'Disabled') { Step "task off: $t" { Disable-ScheduledTask -TaskPath $path -TaskName $leaf | Out-Null } }
}
foreach ($s in Get-Service -Name $offServices -ErrorAction SilentlyContinue | Where-Object StartType -ne 'Disabled') {
    Step "service off: $($s.Name)" { Set-Service $s.Name -StartupType Disabled; Stop-Service $s.Name -Force }
}
foreach ($p in Get-Process -Name $stopProcesses -ErrorAction SilentlyContinue) {
    # re-looked up: a child may already have exited with its parent
    Step "stopped: $($p.ProcessName) ($($p.Id))" { Get-Process -Id $p.Id -ErrorAction SilentlyContinue | Stop-Process -Force }
}

if ($standalone) {
    "done, $failures failure(s)"
    Stop-Transcript | Out-Null
    exit $failures
}
