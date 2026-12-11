# Debloats Windows 11 into an offline, LAN-only multiplayer gaming PC and makes
# LANdrop start elevated at logon. Run elevated as the gaming user (HKCU is that
# user's). Safe to re-run. Log: C:\ProgramData\gaming-pc-setup.log.
#
#   powershell -ExecutionPolicy Bypass -File gaming-pc.ps1 -Name Xerxes
#
# Needs debloat.ps1 next to it (dot-sourced first). LANdrop must be running (any
# user-started copy) so its path can be registered.
# Kept on purpose: Store, Edge/WebView2, Xbox identity/TCUI (games link them),
# XboxGipSvc (controllers), SysMain (games on HDD load faster), Defender
# (Tamper Protection blocks scripted changes; turn it off by hand if wanted).
param([Parameter(Mandatory)][string]$Name)

$ErrorActionPreference = 'Stop'
Start-Transcript -Path C:\ProgramData\gaming-pc-setup.log -Append | Out-Null
$failures = 0
. "$PSScriptRoot\debloat.ps1"   # restore point, telemetry, autostarts; defines Step, Set-RegValue, $HKLMP
$ADV = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Explorer\Advanced'

# --- Look: black taskbar, clean taskbar and Start (as on Zephyr) -------------
Step 'dark taskbar, no transparency' {
    $p = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize'
    Set-RegValue $p SystemUsesLightTheme 0; Set-RegValue $p AppsUseLightTheme 1; Set-RegValue $p EnableTransparency 0; Set-RegValue $p ColorPrevalence 0
}
Step 'taskbar left, no search/task view/widgets' {
    Set-RegValue $ADV TaskbarAl 0; Set-RegValue $ADV ShowTaskViewButton 0; Set-RegValue $ADV TaskbarAnimations 0
    Set-RegValue 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Search' SearchboxTaskbarMode 0
    # Widgets: TaskbarDa and the Dsh policy key are write-protected on 24H2+; removing
    # MicrosoftWindows.Client.WebExperience below takes the button away instead.
}
Step 'Start: no recommendations or tracking' {
    Set-RegValue $ADV Start_IrisRecommendations 0; Set-RegValue $ADV Start_TrackProgs 0; Set-RegValue $ADV Start_TrackDocs 0; Set-RegValue $ADV Start_AccountNotifications 0
}
Step 'Explorer: extensions and hidden files shown' { Set-RegValue $ADV HideFileExt 0; Set-RegValue $ADV Hidden 1 }
Step 'classic context menu' { Set-RegValue 'HKCU:\Software\Classes\CLSID\{86ca1aa0-34aa-4e8b-a509-50c905bae2a2}\InprocServer32' '(default)' '' String }

# --- Updates, background apps ----------------------------------------------
Step 'no automatic updates or driver replacement' {
    Set-RegValue "$HKLMP\Windows\WindowsUpdate\AU" NoAutoUpdate 1
    Set-RegValue "$HKLMP\Windows\WindowsUpdate" ExcludeWUDriversInQualityUpdate 1
    Set-RegValue "$HKLMP\Windows\DeliveryOptimization" DODownloadMode 0
}
Step 'background apps off' { Set-RegValue "$HKLMP\Windows\AppPrivacy" LetAppsRunInBackground 2 }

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
Step 'MMCSS: games first, no network throttling' {
    $sp = 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\Multimedia\SystemProfile'
    Set-RegValue $sp SystemResponsiveness 10          # 10 is the floor Windows honours
    Set-RegValue $sp NetworkThrottlingIndex 0xffffffff
    Set-RegValue "$sp\Tasks\Games" 'GPU Priority' 8; Set-RegValue "$sp\Tasks\Games" Priority 6
    Set-RegValue "$sp\Tasks\Games" 'Scheduling Category' High String; Set-RegValue "$sp\Tasks\Games" 'SFIO Priority' High String
}
Step 'raw mouse (no acceleration), no Sticky Keys hotkey' {
    $m = 'HKCU:\Control Panel\Mouse'
    Set-RegValue $m MouseSpeed '0' String; Set-RegValue $m MouseThreshold1 '0' String; Set-RegValue $m MouseThreshold2 '0' String
    Set-RegValue 'HKCU:\Control Panel\Accessibility\StickyKeys' Flags '506' String
}

# --- Services ----------------------------------------------------------------
foreach ($s in 'PcaSvc','MapsBroker','lfsvc','RetailDemo','wisvc',
               'XblAuthManager','XblGameSave','XboxNetApiSvc','WSearch','Spooler','Fax','PhoneSvc','TrkWks') {
    if (Get-Service $s -ErrorAction SilentlyContinue) {
        Step "service $s disabled" { Set-Service $s -StartupType Disabled; Stop-Service $s -Force }
    } else { "skip service $s (not installed)" }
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
    Set-RegValue "$HKLMP\Windows\OneDrive" DisableFileSyncNGSC 1
    Get-Process OneDrive -ErrorAction SilentlyContinue | Stop-Process -Force
    $setup = @("$env:SystemRoot\System32\OneDriveSetup.exe", "$env:SystemRoot\SysWOW64\OneDriveSetup.exe") +
             @(Get-ChildItem "$env:LOCALAPPDATA\Microsoft\OneDrive\*\OneDriveSetup.exe" -ErrorAction SilentlyContinue | ForEach-Object FullName) |
             Where-Object { Test-Path $_ } | Select-Object -First 1
    if ($setup) { Start-Process $setup '/uninstall' -Wait }
    Remove-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name OneDrive -ErrorAction SilentlyContinue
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
Step 'LANdrop firewall: one inbound rule for every profile' {
    # Windows' first-run prompt allows only the network type active at that moment, so
    # LANdrop went deaf when the wired LAN later became Private. Replace all its rules.
    $exe = (Get-Process LANdrop | Select-Object -First 1).Path
    Get-NetFirewallApplicationFilter | Where-Object Program -like '*\landrop.exe' | Get-NetFirewallRule | Remove-NetFirewallRule
    New-NetFirewallRule -DisplayName 'LANdrop' -Program $exe -Direction Inbound -Action Allow -Profile Any | Out-Null
}
Step 'wired LAN (no gateway, "unidentified") is Private' {
    # Network List Manager policy "Unidentified Networks: Location type Private"; the key is Windows' fixed id for that entry.
    Set-RegValue 'HKLM:\SOFTWARE\Policies\Microsoft\Windows NT\CurrentVersion\NetworkList\Signatures\010103000F0000F0010000000F0000F0C967A3643C3AD745950DA7859209176EF5B87C875FA20DF21951640E807D7C24' Category 1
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
