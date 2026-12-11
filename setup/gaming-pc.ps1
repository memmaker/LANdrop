# Debloats Windows 11 into an offline, LAN-only multiplayer gaming PC and makes
# LANdrop start elevated at logon. Run elevated as the gaming user (HKCU is that
# user's). Safe to re-run. Log: C:\ProgramData\gaming-pc-setup.log.
#
#   powershell -ExecutionPolicy Bypass -File gaming-pc.ps1 -Name Xerxes
#
# LANdrop must be running (any user-started copy) so its path can be registered.
# Kept on purpose: Store, Edge/WebView2, Xbox identity/TCUI (games link them),
# XboxGipSvc (controllers), SysMain (games on HDD load faster), Defender
# (Tamper Protection blocks scripted changes; turn it off by hand if wanted).
param([Parameter(Mandatory)][string]$Name)

$ErrorActionPreference = 'Stop'
Start-Transcript -Path C:\ProgramData\gaming-pc-setup.log -Append | Out-Null
$failures = 0
function Step($what, [scriptblock]$do) {
    try { & $do; "ok   $what" } catch { $script:failures++; "FAIL $what : $($_.Exception.Message)" }
}
function Reg($path, $name, $value, $type = 'DWord') {
    if (!(Test-Path $path)) { New-Item $path -Force | Out-Null }
    New-ItemProperty $path -Name $name -Value $value -PropertyType $type -Force | Out-Null
}
$HKLMP = 'HKLM:\SOFTWARE\Policies\Microsoft'
$HKCUP = 'HKCU:\Software\Policies\Microsoft'
$ADV = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced'

Step 'restore point' {
    Reg 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\SystemRestore' SystemRestorePointCreationFrequency 0
    Enable-ComputerRestore -Drive 'C:\'
    Checkpoint-Computer -Description 'before gaming-pc.ps1' -RestorePointType MODIFY_SETTINGS
}

# --- Look: black taskbar, clean taskbar and Start (as on Zephyr) -------------
Step 'dark taskbar, no transparency' {
    $p = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize'
    Reg $p SystemUsesLightTheme 0; Reg $p AppsUseLightTheme 1; Reg $p EnableTransparency 0; Reg $p ColorPrevalence 0
}
Step 'taskbar left, no search/task view/widgets' {
    Reg $ADV TaskbarAl 0; Reg $ADV ShowTaskViewButton 0; Reg $ADV TaskbarAnimations 0
    Reg 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Search' SearchboxTaskbarMode 0
    # Widgets: TaskbarDa and the Dsh policy key are write-protected on 24H2+; removing
    # MicrosoftWindows.Client.WebExperience below takes the button away instead.
}
Step 'Start: no recommendations or tracking' {
    Reg $ADV Start_IrisRecommendations 0; Reg $ADV Start_TrackProgs 0; Reg $ADV Start_TrackDocs 0; Reg $ADV Start_AccountNotifications 0
}
Step 'Explorer: extensions and hidden files shown' { Reg $ADV HideFileExt 0; Reg $ADV Hidden 1 }
Step 'classic context menu' { Reg 'HKCU:\Software\Classes\CLSID\{86ca1aa0-34aa-4e8b-a509-50c905bae2a2}\InprocServer32' '(default)' '' String }

# --- Telemetry, ads, suggestions, AI ----------------------------------------
Step 'telemetry policies' {
    Reg "$HKLMP\Windows\DataCollection" AllowTelemetry 0
    Reg "$HKLMP\Windows\DataCollection" DoNotShowFeedbackNotifications 1
    Reg "$HKLMP\SQMClient\Windows" CEIPEnable 0
    Reg "$HKLMP\Windows\AppCompat" AITEnable 0
    Reg "$HKLMP\Windows\Windows Error Reporting" Disabled 1
    Reg 'HKCU:\Software\Microsoft\Siuf\Rules' NumberOfSIUFInPeriod 0
}
Step 'ads, tailored experiences, activity history, location' {
    Reg "$HKLMP\Windows\AdvertisingInfo" DisabledByGroupPolicy 1
    Reg 'HKCU:\Software\Microsoft\Windows\CurrentVersion\AdvertisingInfo' Enabled 0
    Reg "$HKCUP\Windows\CloudContent" DisableTailoredExperiencesWithDiagnosticData 1
    Reg "$HKLMP\Windows\CloudContent" DisableWindowsConsumerFeatures 1
    Reg "$HKLMP\Windows\CloudContent" DisableSoftLanding 1
    Reg "$HKLMP\Windows\System" EnableActivityFeed 0
    Reg "$HKLMP\Windows\System" PublishUserActivities 0
    Reg "$HKLMP\Windows\System" UploadUserActivities 0
    Reg "$HKLMP\Windows\LocationAndSensors" DisableLocation 1
    Reg 'HKCU:\Software\Microsoft\Windows\CurrentVersion\UserProfileEngagement' ScoobeSystemSettingEnabled 0
}
Step 'suggested and silently installed content off' {
    $cdm = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\ContentDeliveryManager'
    foreach ($n in 'ContentDeliveryAllowed','FeatureManagementEnabled','OemPreInstalledAppsEnabled','PreInstalledAppsEnabled',
                   'PreInstalledAppsEverEnabled','RotatingLockScreenEnabled','RotatingLockScreenOverlayEnabled',
                   'SilentInstalledAppsEnabled','SoftLandingEnabled','SystemPaneSuggestionsEnabled',
                   'SubscribedContent-310093Enabled','SubscribedContent-338387Enabled','SubscribedContent-338388Enabled',
                   'SubscribedContent-338389Enabled','SubscribedContent-338393Enabled','SubscribedContent-353694Enabled',
                   'SubscribedContent-353696Enabled','SubscribedContent-353698Enabled') { Reg $cdm $n 0 }
}
Step 'web search, Cortana, Copilot, Recall off' {
    Reg "$HKCUP\Windows\Explorer" DisableSearchBoxSuggestions 1
    Reg 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Search' BingSearchEnabled 0
    Reg "$HKLMP\Windows\Windows Search" AllowCortana 0
    Reg "$HKLMP\Windows\Windows Search" ConnectedSearchUseWeb 0
    Reg "$HKCUP\Windows\WindowsCopilot" TurnOffWindowsCopilot 1
    Reg "$HKLMP\Windows\WindowsCopilot" TurnOffWindowsCopilot 1
    Reg "$HKLMP\Windows\WindowsAI" DisableAIDataAnalysis 1
    Reg "$HKLMP\Windows\WindowsAI" AllowRecallEnablement 0
}
Step 'Edge: no telemetry, no background, no startup boost' {
    $e = "$HKLMP\Edge"
    Reg $e MetricsReportingEnabled 0; Reg $e PersonalizationReportingEnabled 0; Reg $e StartupBoostEnabled 0
    Reg $e BackgroundModeEnabled 0; Reg $e HideFirstRunExperience 1; Reg $e ShowRecommendationsEnabled 0
}
Step 'no automatic updates or driver replacement' {
    Reg "$HKLMP\Windows\WindowsUpdate\AU" NoAutoUpdate 1
    Reg "$HKLMP\Windows\WindowsUpdate" ExcludeWUDriversInQualityUpdate 1
    Reg "$HKLMP\Windows\DeliveryOptimization" DODownloadMode 0
}
Step 'background apps off' { Reg "$HKLMP\Windows\AppPrivacy" LetAppsRunInBackground 2 }

# --- Performance ------------------------------------------------------------
Step 'Ultimate Performance plan, no sleep, no hibernate' {
    $ultimate = 'e9a42b02-d5df-448d-aa00-03f14749eb61'
    $mine = '7a1c3e2b-5d4f-4e6a-9b8c-0d1e2f3a4b5c'   # fixed copy, so re-runs find it
    # via cmd: PowerShell 5.1 turns a native command's redirected stderr into a terminating error
    cmd /c "powercfg /query $mine >nul 2>&1"
    if ($LASTEXITCODE -ne 0) { cmd /c "powercfg /duplicatescheme $ultimate $mine >nul"; if ($LASTEXITCODE) { throw 'duplicatescheme failed' } }
    powercfg /setactive $mine; if ($LASTEXITCODE) { throw 'setactive failed' }
    powercfg /change standby-timeout-ac 0; powercfg /change hibernate-timeout-ac 0
    powercfg /hibernate off; if ($LASTEXITCODE) { throw 'hibernate off failed' }
}
Step 'Game Mode on, Game DVR/Game Bar capture off' {
    Reg 'HKCU:\Software\Microsoft\GameBar' AutoGameModeEnabled 1
    Reg 'HKCU:\Software\Microsoft\GameBar' UseNexusForGameBarEnabled 0
    Reg 'HKCU:\System\GameConfigStore' GameDVR_Enabled 0
    Reg 'HKCU:\Software\Microsoft\Windows\CurrentVersion\GameDVR' AppCaptureEnabled 0
    Reg "$HKLMP\Windows\GameDVR" AllowGameDVR 0
}
Step 'MMCSS: games first, no network throttling' {
    $sp = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Multimedia\SystemProfile'
    Reg $sp SystemResponsiveness 10          # 10 is the floor Windows honours
    Reg $sp NetworkThrottlingIndex 0xffffffff
    Reg "$sp\Tasks\Games" 'GPU Priority' 8; Reg "$sp\Tasks\Games" Priority 6
    Reg "$sp\Tasks\Games" 'Scheduling Category' High String; Reg "$sp\Tasks\Games" 'SFIO Priority' High String
}
Step 'raw mouse (no acceleration), no Sticky Keys hotkey' {
    $m = 'HKCU:\Control Panel\Mouse'
    Reg $m MouseSpeed '0' String; Reg $m MouseThreshold1 '0' String; Reg $m MouseThreshold2 '0' String
    Reg 'HKCU:\Control Panel\Accessibility\StickyKeys' Flags '506' String
}

# --- Services and scheduled tasks -------------------------------------------
foreach ($s in 'DiagTrack','dmwappushservice','WerSvc','PcaSvc','MapsBroker','lfsvc','RetailDemo','wisvc',
               'XblAuthManager','XblGameSave','XboxNetApiSvc','WSearch','Spooler','Fax','PhoneSvc','TrkWks') {
    if (Get-Service $s -ErrorAction SilentlyContinue) {
        Step "service $s disabled" { Set-Service $s -StartupType Disabled; Stop-Service $s -Force }
    } else { "skip service $s (not installed)" }
}
foreach ($t in 'Application Experience\Microsoft Compatibility Appraiser','Application Experience\ProgramDataUpdater',
               'Application Experience\StartupAppTask','Application Experience\PcaPatchDbTask',
               'Customer Experience Improvement Program\Consolidator','Customer Experience Improvement Program\UsbCeip',
               'Autochk\Proxy','DiskDiagnostic\Microsoft-Windows-DiskDiagnosticDataCollector',
               'Feedback\Siuf\DmClient','Feedback\Siuf\DmClientOnScenarioDownload',
               'Windows Error Reporting\QueueReporting','Maps\MapsUpdateTask','Maps\MapsToastTask',
               'CloudExperienceHost\CreateObjectTask') {
    $path = '\Microsoft\Windows\' + (Split-Path $t) + '\'; $leaf = Split-Path $t -Leaf
    if (Get-ScheduledTask -TaskPath $path -TaskName $leaf -ErrorAction SilentlyContinue) {
        Step "task $t disabled" { Disable-ScheduledTask -TaskPath $path -TaskName $leaf | Out-Null }
    } else { "skip task $t (not present)" }
}

# --- Apps -------------------------------------------------------------------
foreach ($a in 'Clipchamp.Clipchamp','Microsoft.BingNews','Microsoft.BingWeather','Microsoft.BingSearch',
               'Microsoft.GetHelp','Microsoft.Getstarted','Microsoft.MicrosoftOfficeHub','Microsoft.Office.OneNote',
               'Microsoft.MicrosoftSolitaireCollection','Microsoft.MicrosoftStickyNotes','Microsoft.PowerAutomateDesktop',
               'Microsoft.Todos','Microsoft.WindowsFeedbackHub','Microsoft.WindowsMaps','Microsoft.ZuneMusic',
               'Microsoft.ZuneVideo','Microsoft.YourPhone','Microsoft.Windows.CrossDevice','Microsoft.OutlookForWindows',
               'microsoft.windowscommunicationsapps','Microsoft.Copilot','Microsoft.Windows.Ai.Copilot.Provider',
               'MSTeams','MicrosoftTeams','Microsoft.Windows.DevHome','MicrosoftCorporationII.QuickAssist',
               'Microsoft.WindowsAlarms','Microsoft.WindowsSoundRecorder','Microsoft.WindowsCamera','Microsoft.People',
               'MicrosoftCorporationII.MicrosoftFamily','7EE7776C.LinkedInforWindows','Microsoft.549981C3F5F10',
               'Microsoft.GamingApp','Microsoft.XboxGamingOverlay','Microsoft.XboxSpeechToTextOverlay',
               'Microsoft.Edge.GameAssist','MicrosoftWindows.Client.WebExperience','Microsoft.StartExperiencesApp',
               'Microsoft.SkypeApp','Microsoft.MixedReality.Portal','Microsoft.Microsoft3DViewer','Microsoft.MSPaint',
               'Microsoft.Wallet','Microsoft.MicrosoftJournal') {
    $inst = Get-AppxPackage -AllUsers -Name $a
    $prov = Get-AppxProvisionedPackage -Online | Where-Object DisplayName -eq $a
    if (!$inst -and !$prov) { continue }
    Step "app $a removed" {
        # provisioned first: Remove-AppxPackage -AllUsers also deletes the provisioned files
        $prov | Remove-AppxProvisionedPackage -Online -AllUsers | Out-Null
        Get-AppxPackage -AllUsers -Name $a | Remove-AppxPackage -AllUsers
    }
}
Step 'OneDrive uninstalled and blocked' {
    Reg "$HKLMP\Windows\OneDrive" DisableFileSyncNGSC 1
    Get-Process OneDrive -ErrorAction SilentlyContinue | Stop-Process -Force
    $setup = @("$env:SystemRoot\System32\OneDriveSetup.exe", "$env:SystemRoot\SysWOW64\OneDriveSetup.exe") +
             @(Get-ChildItem "$env:LOCALAPPDATA\Microsoft\OneDrive\*\OneDriveSetup.exe" -ErrorAction SilentlyContinue | ForEach-Object FullName) |
             Where-Object { Test-Path $_ } | Select-Object -First 1
    if ($setup) { Start-Process $setup '/uninstall' -Wait }
    Remove-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name OneDrive -ErrorAction SilentlyContinue
}
Step 'Edge auto-launch removed' {
    $run = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
    (Get-Item $run).Property | Where-Object { $_ -like 'MicrosoftEdgeAutoLaunch_*' } | ForEach-Object { Remove-ItemProperty $run -Name $_ }
}
Step 'Recall feature removed' {
    if (Get-WindowsOptionalFeature -Online -FeatureName Recall -ErrorAction SilentlyContinue | Where-Object State -eq Enabled) {
        Disable-WindowsOptionalFeature -Online -FeatureName Recall -NoRestart -Remove | Out-Null
    }
}

# --- LANdrop: elevated at logon ---------------------------------------------
Step 'LANdrop logon task (highest privileges)' {
    # The one copy is wherever LANdrop runs from (Desktop on our machines); no second copy.
    $exe = (Get-Process LANdrop -ErrorAction SilentlyContinue | Select-Object -First 1).Path
    if (!$exe) { throw 'LANdrop is not running: start it once so the task knows its path' }
    # Stored as MACHINE\user: after a rename the task still fires (SID kept), but in-place
    # edits (Set-ScheduledTask) fail; this -Force re-register replaces it cleanly.
    $user = $env:USERNAME
    Register-ScheduledTask -TaskName LANdrop -Force `
        -Action (New-ScheduledTaskAction -Execute $exe) `
        -Trigger (New-ScheduledTaskTrigger -AtLogOn -User $user) `
        -Principal (New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Highest) `
        -Settings (New-ScheduledTaskSettingsSet -ExecutionTimeLimit 0 -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -MultipleInstances IgnoreNew) | Out-Null
}

Step "rename computer to $Name (applies at reboot)" {
    $pending = (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\ComputerName\ComputerName').ComputerName
    if ($pending -ne $Name) { Rename-Computer -NewName $Name -Force }
}

"done, $failures failure(s)"
Stop-Transcript | Out-Null

# Last: a LANdrop the task did not start (started by hand, unelevated) is swapped for
# the task's elevated instance. Re-registering keeps a running task instance Running.
if ((Get-ScheduledTask -TaskName LANdrop).State -ne 'Running') {
    $old = Get-Process LANdrop -ErrorAction SilentlyContinue
    $old | Stop-Process -Force; $old | Wait-Process -Timeout 10; Start-ScheduledTask -TaskName LANdrop
}
exit $failures
