# Cuttle's runner on a Windows 11 PC: makes a virtual machine on Hyper-V that does
# nothing else than run `cuttle runner`. Read this script, then run it in a window
# of Windows PowerShell on the PC itself, as administrator:
#
#   .\cuttle-hyperv.ps1 -Install -Server https://<name>:8443 -CuttleAddress <IPv4> -Resolver <IPv4>
#       -Iso <Ubuntu's image> -Archive <cuttle_..._linux_amd64.tar.gz> -Sums <SHA256SUMS>
#       -TokenFile <file> -KeyFile <file> [-Mode api-key|subscription] [-RootCert <root.crt>] [-Deny <prefix>,...]
#   .\cuttle-hyperv.ps1 -Verify     compares every setting with what it must be, and changes nothing
#   .\cuttle-hyperv.ps1 -Start      compares them too, and starts the machine if all are right. Windows does this at a restart
#   .\cuttle-hyperv.ps1 -Update -Archive <...> -Sums <SHA256SUMS>     brings another release of Cuttle into the machine
#   .\cuttle-hyperv.ps1 -Remove     takes away what -Install made, after it has asked
#
#   -Server         Cuttle's address for runners
#   -CuttleAddress  the IPv4 address behind that name: both firewalls need it
#   -Resolver       the IPv4 address of the DNS server that the machine asks: a public one, or this PC's own
#   -Iso            ubuntu-24.04.5-live-server-amd64.iso, from https://releases.ubuntu.com/24.04/
#   -Archive, -Sums a release of Cuttle for Linux on amd64, and that release's list of checksums. The list shows
#                   that the copy is whole. It doesn't show who made it, since both come from the same place
#   -TokenFile      what `cuttle runner-token add` made
#   -KeyFile        your Anthropic API key, or with -Mode subscription what `claude setup-token` printed
#   -RootCert       the certificate of your own CA, if Cuttle's https has one
#   -Deny           networks of the plant that the machine must never reach, such as 203.0.113.0/24. Private ones
#                   (10/8, 172.16/12, 192.168/16 ...) and those this PC has a route to are closed anyway
#
# What -Install makes, all of it on this PC:
#   C:\ProgramData\Cuttle           settings.json and a copy of this script, and in the folder Hyper-V the machine's disk
#                                   and the key for its login. Administrators only
#   the switch CuttleNAT            a network of this PC and the machine alone, with the NAT CuttleNAT
#   four rules of Windows Firewall  CuttleNAT-*, for that network's adapter only
#   the virtual machine cuttle      with rules on its adapter that keep it off this PC and off your network
#   two tasks of Windows          Cuttle-Start, when Windows is started anew: -Start. Cuttle-Watch, every 10 minutes: -Watch, which compares
#                                   every setting while the machine is on, and turns the machine off if one is wrong
#   the source Cuttle               in Windows's event log "Application", where these two say what they did
# There is no switch to leave a part of this out: where one can't be had, there is no runner.
[CmdletBinding()]
param(
    [switch]$Install,
    [switch]$Verify,
    [switch]$Start,
    [switch]$Watch,
    [switch]$Update,
    [switch]$Remove,
    [string]$Server,
    [string]$CuttleAddress,
    [string]$Resolver,
    [string]$Iso,
    [string]$Archive,
    [string]$Sums,
    [string]$TokenFile,
    [string]$KeyFile,
    [ValidateSet('api-key', 'subscription')][string]$Mode = 'api-key',
    [string]$RootCert,
    [string[]]$Deny = @(),
    [switch]$Yes # with -Remove: don't ask
)
Set-StrictMode -Version 2
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

# Ubuntu's own list: https://releases.ubuntu.com/24.04/SHA256SUMS
$IsoSum = '97f3d7ffb032c3eb3b23d2c8be9cc76e60c2c1f2c0146ba5ba9fe01cafae0fd8'
$IsoName = 'ubuntu-24.04.5-live-server-amd64.iso'

$VmName = 'cuttle'
$NetName = 'CuttleNAT' # the switch and the NAT
$Admin = 'cuttle-admin' # the machine's login
$Root = Join-Path ([Environment]::GetFolderPath('CommonApplicationData')) 'Cuttle'
$Dir = Join-Path $Root 'Hyper-V'
$Disk = Join-Path $Dir 'cuttle.vhdx'
$Seed = Join-Path $Dir 'seed.vhdx'
# This script, for a PowerShell of its own, and what belongs to Cuttle here. Not in $Dir: Hyper-V gives its own programs full
# control of that folder, and whoever has that can put another file in the place of one, whatever its own access list says.
$Copy = Join-Path $Root 'cuttle-hyperv.ps1'
$Text = $MyInvocation.MyCommand.ScriptContents
$SettingsFile = Join-Path $Root 'settings.json'
$SettingsVersion = 2 # another one when they change: this script then refuses those of an earlier one
$LockFile = Join-Path $Root 'lock'
$LockSeconds = 300 # the longest that anything here waits for another run of this script
$OurFiles = 'cuttle.vhdx', 'seed.vhdx', 'key', 'key.pub', 'known_hosts', 'known_hosts.old', 'known_hosts.try', 'known_hosts.try.old', 'out.txt', 'err.txt'
$SshFiles = 'out.txt', 'err.txt' # what a command in the machine says
$OpenSsh = Join-Path ([Environment]::SystemDirectory) 'OpenSSH'
$HyperVFiles = Join-Path ([Environment]::GetFolderPath('CommonApplicationData')) 'Microsoft\Windows\Hyper-V'

# Networks that no plant's own machine should be reached by, whatever routes there are today.
$AlwaysDenied = '10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '169.254.0.0/16', '100.64.0.0/10', '224.0.0.0/4', '255.255.255.255/32'
# Where the machine's own network can be. The first that is free here is taken.
$Places = '172.31.254.0/29', '192.168.254.0/29', '10.254.254.0/29', '172.30.254.0/29'

# The services between the PC and the machine, by number: their names are in Windows's own language.
$ServicesOff = '2A34B1C2-FD73-4043-8A5B-DD2159BC743F', '5CED1297-4598-4915-A5FC-AD21BB4D02A4', '6C09BB55-D683-4DA0-8931-C9BF705F6480' # data exchange, backups, file copy
$ServicesOn = '84EAAE65-2F2E-45F5-9BB5-0E857DC8EB47', '9F8233AC-BE49-4C79-8EE3-E7E1985B2077', '2497F4DE-E9FA-4204-80E4-4B75C46419C0' # heartbeat, shutdown, time

# What may be bound to this PC's adapter on that network. Everything else goes, seen or hidden: a frame that isn't IP
# gets past every rule below, so only what isn't bound here is safe from it.
$BindingsKept = @(
    'ms_tcpip'        # IPv4: ssh and the NAT need it
    'ms_netbt'        # NetBIOS over IPv4: it stands on ms_tcpip, takes no frames itself, and is off by a setting of its own
    'ms_netbios'      # the programs' side of NetBIOS: it stands on ms_netbt, and never sees a frame
    'ms_ndiscap'      # Windows's own packet capture: it only copies, and only while an administrator captures
    'ms_wfplwf_lower' # Windows Firewall's own filter: without it the rules below would do less
    'ms_wfplwf_upper' # the same, one layer up
)

$SidSystem = 'S-1-5-18'
$SidAdmins = 'S-1-5-32-544'
$SidMachines = 'S-1-5-83-0' # NT VIRTUAL MACHINE\Virtual Machines
$SidHyperV = 'S-1-15-3-1024-2268835264-3721307629-241982045-173645152-1490879176-104643441-2915960892-1612460704' # Hyper-V's own programs

function Say([string]$text) { Write-Host "cuttle: $text" }
function Stop-Here([string]$text) { throw (New-Object InvalidOperationException $text) }

# What the machine printed, before it comes on the screen: plain characters only.
function ConvertTo-Plain([string]$text) { ($text -replace '[^\x20-\x7E\n]', '').Trim() }

# --- Addresses ---

function Test-Address([string]$a) {
    if ($a -notmatch '^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\z') { return $false }
    foreach ($n in $a.Split('.')) { if ([int]$n -gt 255 -or ($n.Length -gt 1 -and $n[0] -eq '0')) { return $false } }
    $first = [int]$a.Split('.')[0]
    return $first -ne 0 -and $first -ne 127 -and $first -lt 224
}

# Test-Prefix PREFIX: a network as Windows writes one. Any but the whole internet.
function Test-Prefix([string]$p) {
    if ($p -notmatch '^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})/([1-9]|[12][0-9]|3[0-2])\z') { return $false }
    foreach ($n in $p.Split('/')[0].Split('.')) { if ([int]$n -gt 255) { return $false } }
    return $true
}

# Get-Ends PREFIX: this PC's address and the machine's, in one of the places above.
function Get-Ends([string]$prefix) {
    $base = $prefix.Split('/')[0]
    return @{ Host = $base -replace '0$', '1'; Guest = $base -replace '0$', '2' }
}

function ConvertTo-Number([string]$a) {
    $n = [int64]0
    foreach ($p in $a.Split('.')) { $n = $n * 256 + [int]$p }
    return $n
}

# Get-Range PREFIX: its first and last address, as numbers.
function Get-Range([string]$prefix) {
    $p = $prefix.Split('/')
    $bits = 32
    if ($p.Count -eq 2) { $bits = [int]$p[1] }
    $size = [int64][math]::Pow(2, 32 - $bits)
    $n = ConvertTo-Number $p[0]
    $from = $n - $n % $size
    return @{ From = $from; To = $from + $size - 1 }
}

function Test-Overlap([string]$a, [string]$b) {
    $x = Get-Range $a; $y = Get-Range $b
    return $x.From -le $y.To -and $y.From -le $x.To
}

# Test-Covered PREFIX LIST: is the whole prefix inside one of the list?
function Test-Covered([string]$prefix, [string[]]$list) {
    $x = Get-Range $prefix
    foreach ($l in $list) { $y = Get-Range $l; if ($y.From -le $x.From -and $x.To -le $y.To) { return $true } }
    return $false
}

# Where this PC gets without its default route: its routes and its own addresses.
function Get-Reach {
    $all = @(Get-NetRoute -AddressFamily IPv4 | ForEach-Object { $_.DestinationPrefix }) +
        @(Get-NetIPAddress -AddressFamily IPv4 | ForEach-Object { "$($_.IPAddress)/32" })
    return @($all | Where-Object { $_ -ne '0.0.0.0/0' -and $_ -notlike '127.*' } | Sort-Object -Unique)
}

function Get-Uncovered([string[]]$reach, [string[]]$denied) { return @($reach | Where-Object { -not (Test-Covered $_ $denied) }) }

# Read-Server URL: the name and the port in it.
function Read-Server([string]$url) {
    if ($url -notmatch '^https://([A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?)(:([1-9][0-9]{0,4}))?\z') { Stop-Here "-Server must be https://<name>:8443, and is `"$url`"." }
    $name = $Matches[1]
    $port = 443
    if ($Matches.ContainsKey(4)) { $port = [int]$Matches[4] }
    if ($port -gt 65535 -or $name -match '\.\.|^localhost\z') { Stop-Here "-Server must be https://<name>:8443, and is `"$url`"." }
    return @{ Name = $name; Port = $port }
}

# --- The rules on the machine's adapter (Hyper-V's "extended" port ACLs) ---

# One rule. Those with a higher weight come first.
function New-Rule($direction, $action, $remote, $localPort, $remotePort, $protocol, $stateful, $weight) {
    return [pscustomobject]@{ Direction = $direction; Action = $action; RemoteIPAddress = $remote; LocalPort = $localPort
        RemotePort = $remotePort; Protocol = $protocol; Stateful = $stateful; Weight = $weight }
}

# Weights: 1 refuses everything; 100 to 199 the web, for updates and Anthropic; 1000 to 8999 what must stay closed, one
# for each network; from 9000 the few single addresses that are open all the same.
function Get-Rules($s) {
    foreach ($d in 'Inbound', 'Outbound') {
        New-Rule $d 'Deny' 'ANY' 'ANY' 'ANY' 'ANY' $false 1
        New-Rule $d 'Deny' '::/0' 'ANY' 'ANY' 'ANY' $false 1000
    }
    New-Rule 'Outbound' 'Allow' '0.0.0.0/0' 'ANY' '80' 'TCP' $true 100
    New-Rule 'Outbound' 'Allow' '0.0.0.0/0' 'ANY' '443' 'TCP' $true 101
    $w = 1000
    foreach ($p in $s.Denied) {
        $w++
        if ($w -gt 8999) { Stop-Here 'There are too many networks to close.' }
        foreach ($d in 'Inbound', 'Outbound') { New-Rule $d 'Deny' $p 'ANY' 'ANY' 'ANY' $false $w }
    }
    New-Rule 'Outbound' 'Allow' $s.Resolver 'ANY' '53' 'UDP' $true 9000
    New-Rule 'Outbound' 'Allow' $s.Resolver 'ANY' '53' 'TCP' $true 9001
    New-Rule 'Outbound' 'Allow' $s.CuttleAddress 'ANY' "$($s.Port)" 'TCP' $true 9002
    New-Rule 'Inbound' 'Allow' $s.HostAddress '22' 'ANY' 'TCP' $true 9003
}

# Windows lists rules of one weight in changing order, so they are compared as sorted lines.
function Format-Rule($r) {
    $local = 'ANY'
    if ($r.PSObject.Properties['LocalIPAddress']) { $local = $r.LocalIPAddress }
    $f = foreach ($v in $r.Direction, $r.Action, $local, $r.RemoteIPAddress, $r.LocalPort, $r.RemotePort, $r.Protocol, $r.Stateful, $r.Weight) {
        $v = "$v" -replace '/32$', ''
        if ($v) { $v } else { 'ANY' }
    }
    return $f -join ' '
}
function Format-Rules($rules) { return (@($rules | Where-Object { $_ } | ForEach-Object { Format-Rule $_ }) | Sort-Object) -join "`n" }

# --- Who may open a file ---

# The machine's own account: its number is made from the machine's.
function Get-VmSid([string]$id) {
    $b = ([guid]$id).ToByteArray()
    return 'S-1-5-83-1-' + ((0, 4, 8, 12 | ForEach-Object { [BitConverter]::ToUInt32($b, $_) }) -join '-')
}

# Get-AclFaults SDDL ALLOWED OWN: what is wrong with an access list. ALLOWED has the most that each account may have. OWN: nothing may be inherited.
function Get-AclFaults([string]$sddl, [hashtable]$allowed, [bool]$own) {
    $d = New-Object Security.AccessControl.RawSecurityDescriptor $sddl
    if (-not $d.Owner -or $d.Owner.Value -notin $SidSystem, $SidAdmins) { "it belongs to $($d.Owner)" }
    if ($own -and -not ($d.ControlFlags -band [Security.AccessControl.ControlFlags]::DiscretionaryAclProtected)) { 'it takes over the rights of the folder above' }
    if ($null -eq $d.DiscretionaryAcl) { return 'everybody may do everything' }
    foreach ($a in $d.DiscretionaryAcl) {
        $sid = $a.SecurityIdentifier.Value
        if (-not $allowed.ContainsKey($sid) -or $a.AceQualifier -ne 'AccessAllowed') { "it has an entry for $sid" }
        elseif ($a.AccessMask -band -bnot $allowed[$sid]) { "$sid may do more than it should ($('0x{0:x}' -f $a.AccessMask))" }
    }
}

# Get-Allowed WHAT VMID: the accounts for a folder or file of ours. Hyper-V adds entries of its own when the machine is made.
function Get-Allowed([string]$what, [string]$vmId) {
    $a = @{ $SidSystem = -1; $SidAdmins = -1 }
    # Not a file: Hyper-V's worker of a machine could change the settings then, by which an administrator's -Remove goes.
    if ($what -in 'folder', 'disk') { $a[$SidHyperV] = -1 }
    if ($what -eq 'folder') {
        $a['S-1-3-0'] = -1 # who makes a file there: only one of these can
        $a[$SidMachines] = 0x12008f -bor 0x80000006
    }
    if ($what -eq 'disk' -and $vmId) { $a[(Get-VmSid $vmId)] = 0x12019f }
    return $a
}

function Get-FileFaults([string]$path, [string]$what, [string]$vmId) {
    $i = Get-Item -LiteralPath $path -Force
    # So Windows says it when the file went away since that line.
    if ([int]$i.Attributes -eq -1) { throw (New-Object IO.FileNotFoundException "$path is gone") }
    if ($i.Attributes -band [IO.FileAttributes]::ReparsePoint) { return "$path is a link" }
    foreach ($f in Get-AclFaults (Get-Acl -LiteralPath $path).Sddl (Get-Allowed $what $vmId) ($what -ne 'disk')) { "${path}: $f" }
}

$PrivateFolder = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
$PrivateFile = "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"

# A new folder has its access list from its first moment. Over one that is there already CreateDirectory does nothing.
function New-PrivateFolder([string]$path) {
    if (Test-Path -LiteralPath $path) { Stop-Here "$path is there already. It isn't used." }
    $sec = New-Object Security.AccessControl.DirectorySecurity
    $sec.SetSecurityDescriptorSddlForm($PrivateFolder)
    [void][IO.Directory]::CreateDirectory($path, $sec)
}

# New-PrivateFile PATH: an empty file that takes over nothing from the folder. When the machine is made, Hyper-V gives
# itself full control of the folder and of everything in it that does.
function New-PrivateFile([string]$path) {
    $sec = New-Object Security.AccessControl.FileSecurity
    $sec.SetSecurityDescriptorSddlForm($PrivateFile)
    ([IO.File]::Create($path, 4096, [IO.FileOptions]::None, $sec)).Dispose()
    # Over a file that is there already, Create leaves the old list.
    $faults = @(Get-FileFaults $path 'file' '')
    if ($faults) { Stop-Here "$($faults -join '; '). It isn't used." }
}

# Any account can make a folder in ProgramData, so one that is there already is looked at first, in every mode.
function Assert-Folders([bool]$both) {
    $faults = @(Get-FileFaults $Root 'root' '')
    if ($both) { $faults += @(Get-FileFaults $Dir 'folder' '') }
    if ($faults) { Stop-Here "Somebody else than an administrator may have changed Cuttle's folder: $($faults -join '; '). Nothing in it is used." }
}

# Whether a file was gone or in use: 32 and 33 are in use, and 1175 to 1177 a replacement that Windows didn't finish.
function Test-Passing($fault) {
    if ("$($fault.CategoryInfo.Category)" -eq 'ObjectNotFound') { return $true }
    for ($e = $fault.Exception; $e; $e = $e.InnerException) {
        if ($e -is [IO.FileNotFoundException] -or $e -is [Management.Automation.ItemNotFoundException]) { return $true }
        if ($e -is [IO.IOException] -and ($e.HResult -band 0xffff) -in 32, 33, 1175, 1176, 1177) { return $true }
    }
    return $false
}

# Wait-File DO: while one run replaces a file, another finds none there for a moment, or can't open it. So that is tried
# again for 3 seconds. Whatever else is wrong counts at once.
function Wait-File([scriptblock]$do) {
    $until = (Get-Date).AddSeconds(3)
    while ($true) {
        try { return & $do } catch { if (-not (Test-Passing $_) -or (Get-Date) -ge $until) { throw } }
        Start-Sleep -Milliseconds 50
    }
}

# Set-PrivateFile PATH TEXT: another file takes its place, so a run that is cut off never leaves a half one there. The tests
# see only the end of it, and would pass without that: keep it. For a reader it is not one step.
function Set-PrivateFile([string]$path, [string]$text) {
    New-PrivateFile "$path.new"
    [IO.File]::WriteAllText("$path.new", $text, [Text.Encoding]::ASCII)
    Wait-File { if (Test-Path -LiteralPath $path) { [IO.File]::Replace("$path.new", $path, [NullString]::Value) } else { [IO.File]::Move("$path.new", $path) } }
    $faults = @(Wait-File { Get-FileFaults $path 'file' '' })
    if ($faults) { Stop-Here "$($faults -join '; '). It isn't used." }
}

function Remove-EmptyFolder([string]$path) {
    if ((Test-Path -LiteralPath $path) -and -not @(Get-ChildItem -LiteralPath $path -Force)) { Remove-Item -LiteralPath $path -Force }
}

function Test-Installed { return (Test-Path -LiteralPath $SettingsFile) -or (Test-Path -LiteralPath $Dir) }

$OtherVersion = "Cuttle's machine on this PC was made by another version of this script, which keeps its settings in another way. Take it away with the script that made it (-Remove), then install it anew with this one. That script is $Copy or, from the first version, $(Join-Path $Dir 'cuttle-hyperv.ps1')."

function Read-Settings {
    Assert-Folders (Test-Path -LiteralPath $Dir)
    $json = Wait-File {
        if (-not (Test-Path -LiteralPath $SettingsFile)) {
            # Where the first version had them.
            if (Test-Path -LiteralPath (Join-Path $Dir 'settings.json')) { Stop-Here $OtherVersion }
            throw (New-Object IO.FileNotFoundException "$SettingsFile is missing, so what belongs to Cuttle here is unknown.")
        }
        $faults = @(Get-FileFaults $SettingsFile 'file' '')
        if ($faults) { Stop-Here "$($faults -join '; '). It isn't used." }
        Get-Content -LiteralPath $SettingsFile -Raw
    }
    $s = $json | ConvertFrom-Json
    Assert-Settings $s
    return $s
}

# Every value goes into a command somewhere, so each must be of the kind that -Install writes.
function Assert-Settings($s) {
    $has = @{}
    if ($s -is [Management.Automation.PSCustomObject]) { foreach ($p in $s.PSObject.Properties) { $has[$p.Name] = $p.Value } }
    if ($has['Version'] -isnot [int]) { Stop-Here "$SettingsFile can't be read as settings of Cuttle. It isn't used." }
    if ($has['Version'] -ne $SettingsVersion) { Stop-Here $OtherVersion }
    $faults = @(Get-SettingsFaults $has)
    if ($faults) { Stop-Here "$SettingsFile isn't as -Install writes it: $($faults -join ', '). It isn't used." }
}

# Get-SettingsFaults VALUES: the names of those that can't be right.
function Get-SettingsFaults([hashtable]$has) {
    foreach ($n in 'MadeRoot', 'MadeSource', 'OwnCa', 'Ready') { if ($has[$n] -isnot [bool]) { $n } }
    # Empty until there is one: -Remove must be able to read what an installation that was cut off has left.
    foreach ($n in 'SwitchId', 'AdapterId', 'VmId') { if ($has[$n] -isnot [string] -or $has[$n] -notmatch '^([0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12})?\z') { $n } }
    foreach ($n in 'CuttleAddress', 'Resolver') { if ($has[$n] -isnot [string] -or -not (Test-Address $has[$n])) { $n } }
    if ($has['Mode'] -cnotin 'api-key', 'subscription') { 'Mode' }
    $u = $null
    if ($has['Server'] -is [string]) { try { $u = Read-Server $has['Server'] } catch { $u = $null } }
    if (-not $u) { 'Server' } elseif ($has['Port'] -isnot [int] -or $has['Port'] -ne $u.Port) { 'Port' }
    if ($has['Prefix'] -isnot [string] -or $has['Prefix'] -notin $Places) { 'Prefix' }
    else {
        $at = Get-Ends $has['Prefix']
        if ("$($has['HostAddress'])" -cne $at.Host) { 'HostAddress' }
        if ("$($has['GuestAddress'])" -cne $at.Guest) { 'GuestAddress' }
    }
    $closed = @($has['Denied'])
    # Counted: a list of one empty text is no fault to Windows PowerShell.
    if (@($AlwaysDenied | Where-Object { $_ -notin $closed }).Count -gt 0 -or @($closed | Where-Object { $_ -isnot [string] -or -not (Test-Prefix $_) }).Count -gt 0) { 'Denied' }
}

function Save-Settings($s) { Set-PrivateFile $SettingsFile (ConvertTo-Json $s) }

# --- One at a time ---

# Enter-Lock SECONDS: only one run of this script at a time changes something. Windows closes the file when the program
# ends, however it ends, and deletes it then. In our folder nobody but an administrator can hold it, so the folder is looked
# at first (Assert-Folders).
function Enter-Lock([int]$seconds) {
    $end = (Get-Date).AddSeconds($seconds); $told = $false
    while ($true) {
        try { $script:Lock = [IO.FileStream]::new($LockFile, [IO.FileMode]::OpenOrCreate, [IO.FileAccess]::ReadWrite, [IO.FileShare]::None, 1, [IO.FileOptions]::DeleteOnClose); return }
        catch { if ((Get-Date) -ge $end) { Stop-Here "Another run of this script is at work, or $LockFile can't be opened." } }
        if (-not $told) { $told = $true; Say "another run of this script is at work: waiting for it, $seconds seconds at most" }
        Start-Sleep -Seconds 1
    }
}
function Exit-Lock { if ($script:Lock) { $script:Lock.Dispose(); $script:Lock = $null } }

# --- Windows's event log, for what runs without a window ---

$EventSource = 'Cuttle'
# 1: started. 2: not started. 3: taken down. 4: it should be off, and isn't, or that can't be told. 5: another run was at work.
function Write-Happening([int]$id, [string]$text) {
    Say $text
    $type = switch ($id) { 1 { 'Information' } 5 { 'Information' } default { 'Error' } }
    if ($text.Length -gt 8000) { $text = $text.Substring(0, 8000) + ' ...' }
    try { Write-EventLog -LogName Application -Source $EventSource -EventId $id -EntryType $type -Message $text } catch { Say "it can't be written to Windows's event log: $($_.Exception.Message)" }
}

# The log that this source writes to, or nothing if there is no such source.
function Get-SourceLog { if ([Diagnostics.EventLog]::SourceExists($EventSource)) { return [Diagnostics.EventLog]::LogNameFromSourceName($EventSource, '.') } }

# --- The two tasks ---

$TaskStart = 'Cuttle-Start'
$TaskWatch = 'Cuttle-Watch'
# The rounds begin on a day long ago: from today, a clock that is put back would end them.
$LongAgo = [datetime]'2020-01-01'
$PowerShellExe = Join-Path ([Environment]::SystemDirectory) 'WindowsPowerShell\v1.0\powershell.exe'

function Get-TaskArguments([string]$name) { return "-NoProfile -NonInteractive -ExecutionPolicy Bypass -File `"$Copy`" $(if ($name -eq $TaskStart) { '-Start' } else { '-Watch' })" }

# A round that hangs is ended before it costs a second one: Windows starts no new one beside it.
function Get-TaskLimit([string]$name) { if ($name -eq $TaskStart) { return 30 } else { return 15 } }

function New-Task([string]$name) {
    if ($name -eq $TaskStart) { $t = New-ScheduledTaskTrigger -AtStartup }
    else { $t = New-ScheduledTaskTrigger -Once -At $LongAgo -RepetitionInterval (New-TimeSpan -Minutes 10) }
    $p = @{
        TaskName = $name; TaskPath = '\'; Trigger = $t
        Action = New-ScheduledTaskAction -Execute $PowerShellExe -Argument (Get-TaskArguments $name)
        Principal = New-ScheduledTaskPrincipal -UserId $SidSystem -LogonType ServiceAccount -RunLevel Highest
        # A laptop on its battery needs both as well.
        Settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Minutes (Get-TaskLimit $name))
    }
    [void](Register-ScheduledTask @p)
}

function Format-Task([string]$name) {
    $when = if ($name -eq $TaskStart) { 'when Windows starts' } else { 'every PT10M' }
    return "$name, on, as $SidSystem (Highest), ${when}, PT$(Get-TaskLimit $name)M at most: $PowerShellExe $(Get-TaskArguments $name)"
}

# One of them, as Windows has it now, in the same words.
function Read-Task([string]$name) {
    if ("$((Get-Service Schedule).Status)" -ne 'Running') { return "Windows's Task Scheduler does not run" }
    $k = @(Get-ScheduledTask -TaskName $name -TaskPath '\' -ErrorAction SilentlyContinue)
    if ($k.Count -ne 1) { return "$name is missing" }
    $k = $k[0]; $a = @($k.Actions); $t = @($k.Triggers); $g = $k.Settings
    if ($a.Count -ne 1 -or $t.Count -ne 1) { return "$name has $($a.Count) actions and $($t.Count) triggers" }
    $who = "$($k.Principal.UserId)"
    if ($who -notlike 'S-1-*') { $who = (New-Object Security.Principal.NTAccount $who).Translate([Security.Principal.SecurityIdentifier]).Value }
    $kind = "$($t[0].CimClass.CimClassName)"
    $when = if ($kind -eq 'MSFT_TaskBootTrigger') { 'when Windows starts' } elseif ($kind -eq 'MSFT_TaskTimeTrigger') { "every $($t[0].Repetition.Interval)" } else { "at another time ($kind)" }
    $on = if ("$($k.State)" -eq 'Disabled' -or -not $g.Enabled -or -not $t[0].Enabled) { 'OFF' } else { 'on' }
    $r = "$name, $on, as $who ($($k.Principal.RunLevel)), ${when}, $($g.ExecutionTimeLimit) at most: $($a[0].Execute) $($a[0].Arguments)"
    if ($t[0].EndBoundary -or ($t[0].Repetition -and $t[0].Repetition.Duration)) { $r += '. But not for ever' }
    if ($kind -eq 'MSFT_TaskTimeTrigger' -and [datetime]$t[0].StartBoundary -gt $LongAgo.AddDays(1)) { $r += ". But only from $($t[0].StartBoundary)" }
    if ($g.DisallowStartIfOnBatteries -or $g.StopIfGoingOnBatteries) { $r += '. But not on a battery' }
    if (-not $g.StartWhenAvailable) { $r += '. But a time that was missed is not made up for' }
    if ("$($g.MultipleInstances)" -ne 'IgnoreNew') { $r += '. But more than one at a time' }
    if ($g.RunOnlyIfIdle -or $g.RunOnlyIfNetworkAvailable) { $r += '. But only when the PC is idle or has a network' }
    return $r
}

# --- What this PC must have ---

# This PC's adapter on the machine's network. Its name can be changed, so it is found by its switch.
function Get-HostAdapter {
    $m = @(Get-VMNetworkAdapter -ManagementOS | Where-Object { $_.SwitchName -eq $NetName })
    if ($m.Count -ne 1) { Stop-Here "this PC has $($m.Count) adapters on the switch $NetName, and must have one" }
    return Get-NetAdapter -IncludeHidden | Where-Object { $_.DeviceID -eq $m[0].DeviceId }
}

# -AllBindings: without it Windows leaves some out of the list.
function Get-ExtraBindings {
    Get-NetAdapterBinding -Name (Get-HostAdapter).Name -AllBindings | Where-Object { $_.Enabled -and $_.ComponentID -notin $BindingsKept } | ForEach-Object { $_.ComponentID }
}

# The rules of Windows Firewall, for that adapter alone. It shall answer nothing that comes from the machine, and ask
# nothing there for names, which a taken over machine could answer. ssh from here to the machine still works.
function Get-FirewallRules([string]$alias) {
    $names = '5355', '5353', '137'
    @{ Name = 'CuttleNAT-all-in'; Direction = 'Inbound'; Protocol = 'Any'; LocalPort = @('Any'); RemotePort = @('Any'); Alias = $alias }
    @{ Name = 'CuttleNAT-names-in'; Direction = 'Inbound'; Protocol = 'UDP'; LocalPort = $names; RemotePort = @('Any'); Alias = $alias }
    @{ Name = 'CuttleNAT-names-out'; Direction = 'Outbound'; Protocol = 'UDP'; LocalPort = @('Any'); RemotePort = $names; Alias = $alias }
    @{ Name = 'CuttleNAT-ssdp-out'; Direction = 'Outbound'; Protocol = 'UDP'; LocalPort = @('Any'); RemotePort = @('1900'); Alias = $alias }
}
$FirewallNames = @(Get-FirewallRules '' | ForEach-Object { $_.Name })

function Format-FirewallRule($r) {
    return "$($r.Name) $($r.Direction) $($r.Protocol) from port $($r.LocalPort -join ',') to port $($r.RemotePort -join ',') on $($r.Alias): Block, on, for every address and program"
}

# One of them, as Windows has it now, in the same words.
function Read-FirewallRule([string]$name) {
    $r = @(Get-NetFirewallRule -Name $name -ErrorAction SilentlyContinue)
    if ($r.Count -ne 1) { return "$name is missing" }
    $r = $r[0]
    $p = $r | Get-NetFirewallPortFilter
    $a = $r | Get-NetFirewallAddressFilter
    $i = $r | Get-NetFirewallInterfaceFilter
    $x = $r | Get-NetFirewallApplicationFilter
    $v = $r | Get-NetFirewallServiceFilter
    $t = Format-FirewallRule @{ Name = $name; Direction = $r.Direction; Protocol = $p.Protocol; LocalPort = $p.LocalPort; RemotePort = $p.RemotePort; Alias = ($i.InterfaceAlias -join ',') }
    if ("$($r.Enabled)" -ne 'True') { $t += '. But it is OFF' }
    if ("$($r.Action)" -ne 'Block') { $t += ". But its action is $($r.Action)" }
    foreach ($o in "$($r.Profile)", "$($a.LocalAddress)", "$($a.RemoteAddress)", "$($x.Program)", "$($v.Service)") { if ($o -ne 'Any') { $t += ". But only for $o" } }
    return $t
}

# Windows Firewall itself: these rules rest on it.
function Get-FirewallFaults([string]$alias) {
    if ("$((Get-Service mpssvc).Status)" -ne 'Running') { 'Windows Firewall does not run' }
    foreach ($p in Get-NetFirewallProfile -PolicyStore ActiveStore) {
        if ("$($p.Enabled)" -ne 'True') { "Windows Firewall is off for the profile $($p.Name)" }
        if ("$($p.AllowLocalFirewallRules)" -eq 'False') { "a policy ignores this PC's own rules in the profile $($p.Name)" }
        if ($alias -and $alias -in @($p.DisabledInterfaceAliases)) { "Windows Firewall is off for $alias in the profile $($p.Name)" }
    }
    foreach ($p in Get-OtherFirewalls) { "another product has taken over the firewall: $p" }
}

function Get-OtherFirewalls {
    $list = New-Object -ComObject HNetCfg.FwProducts
    if ($list.Count) { foreach ($p in $list) { if (@($p.RuleCategories) -contains 2) { $p.DisplayName } } } # 2: the firewall's rules
    # Those that say they are on, by a bit of their state.
    Get-CimInstance -Namespace root/SecurityCenter2 -ClassName FirewallProduct | Where-Object { $_.productState -band 0x1000 } | ForEach-Object { $_.displayName }
}

# These two are right only when -Install has done all of its work on this PC. Until then its own looks leave them out, and -Watch does.
$WholeInstall = 'the installation'
$NotYet = $TaskStart, $WholeInstall

# Every setting, one line each: its name, what it must be, and how it is read. An empty Want: nothing may be found.
function Get-Checks($s) {
    $alias = "vEthernet ($NetName)"
    function Check($name, $want, $read) { return @{ Name = $name; Want = $want; Read = $read } }

    Check 'Windows Firewall' '' { Get-FirewallFaults "vEthernet ($NetName)" }
    Check "this PC's adapter" $alias { (Get-HostAdapter).Name }
    foreach ($r in Get-FirewallRules $alias) {
        Check "firewall rule $($r.Name)" (Format-FirewallRule $r) ([scriptblock]::Create("Read-FirewallRule '$($r.Name)'"))
    }
    Check 'bound to that adapter, beside IPv4' '' {
        if (-not (Get-NetAdapterBinding -Name (Get-HostAdapter).Name -ComponentID ms_tcpip).Enabled) { 'IPv4 is missing' }
        Get-ExtraBindings
    }
    Check 'NetBIOS on that adapter' '2 (off)' { "$((Get-CimInstance Win32_NetworkAdapterConfiguration -Filter "InterfaceIndex=$((Get-HostAdapter).ifIndex)").TcpipNetbiosOptions) (off)" }
    Check "this PC's address there" "$($s.HostAddress)/29" { Get-NetIPAddress -AddressFamily IPv4 -InterfaceIndex (Get-HostAdapter).ifIndex | ForEach-Object { "$($_.IPAddress)/$($_.PrefixLength)" } }
    Check 'the switch' 'Internal' { "$((Get-VMSwitch -Name $NetName).SwitchType)" }
    Check 'the NAT' "$NetName $($s.Prefix)" { Get-NetNat | Where-Object { $_.Name -eq $NetName } | ForEach-Object { "$($_.Name) $($_.InternalIPInterfaceAddressPrefix)" } }
    Check 'ways in through the NAT' '' { Get-NetNatStaticMapping | Where-Object { $_.NatName -eq $NetName } | ForEach-Object { "$($_.Protocol) $($_.ExternalPort) to $($_.InternalIPAddress):$($_.InternalPort)" } }
    Check 'other machines on that switch' '' { Get-VMNetworkAdapter -VMName * | Where-Object { $_.SwitchName -eq $NetName -and $_.VMName -ne $VmName } | ForEach-Object { $_.VMName } }

    Check 'the virtual machine' $s.VmId { Get-VM -Name $VmName | ForEach-Object { "$($_.Id)" } }
    Check 'its kind and size' 'generation 2, 6144 MB fixed, 2 processors' {
        $v = Get-VM -Name $VmName
        $m = if ($v.DynamicMemoryEnabled) { 'changing' } else { 'fixed' }
        "generation $($v.Generation), $($v.MemoryStartup / 1MB) MB $m, $($v.ProcessorCount) processors"
    }
    Check 'checkpoints' 'Disabled, automatic False, there are 0' { $v = Get-VM -Name $VmName; "$($v.CheckpointType), automatic $($v.AutomaticCheckpointsEnabled), there are $(@(Get-VMSnapshot -VMName $VmName).Count)" }
    Check 'when Windows starts and stops' 'Nothing, ShutDown' { $v = Get-VM -Name $VmName; "$($v.AutomaticStartAction), $($v.AutomaticStopAction)" }
    Check 'the enhanced session' 'VMBus' { "$((Get-VM -Name $VmName).EnhancedSessionTransportType)" }
    Check 'Secure Boot' 'On, MicrosoftUEFICertificateAuthority' { $f = Get-VMFirmware -VMName $VmName; "$($f.SecureBoot), $($f.SecureBootTemplate)" }
    Check 'nested virtualization' 'False' { "$((Get-VMProcessor -VMName $VmName).ExposeVirtualizationExtensions)" }
    Check 'services between this PC and the machine' ((@($ServicesOff | ForEach-Object { "$_ off" }) + @($ServicesOn | ForEach-Object { "$_ on" }) | Sort-Object) -join "`n") {
        (@(Get-VMIntegrationService -VMName $VmName | ForEach-Object { "$($_.Id.Split('\')[-1].ToUpper()) $(if ($_.Enabled) { 'on' } else { 'off' })" }) | Sort-Object) -join "`n"
    }
    Check 'its network adapter' "$NetName, false addresses Off, DHCP guard On, router guard On, mirroring None" {
        Get-VMNetworkAdapter -VMName $VmName | ForEach-Object { "$($_.SwitchName), false addresses $($_.MacAddressSpoofing), DHCP guard $($_.DhcpGuard), router guard $($_.RouterGuard), mirroring $($_.PortMirroringMode)" }
    }
    Check 'the rules on its adapter' (Format-Rules (Get-Rules $s)) { Format-Rules (Get-VMNetworkAdapterExtendedAcl -VMName $VmName) }
    Check 'older rules on its adapter' '' { Get-VMNetworkAdapterAcl -VMName $VmName | ForEach-Object { "$($_.Action) $($_.Direction)" } }
    Check "networks of this PC that those rules don't close" '' { Get-Uncovered (Get-Reach) $s.Denied }
    Check 'its disks' $Disk { Get-VMHardDiskDrive -VMName $VmName | ForEach-Object { Format-Disk $_.Path (Get-VM -Name $VmName) } }
    Check 'its DVD drives' '' { Get-VMDvdDrive -VMName $VmName | ForEach-Object { "a drive with `"$($_.Path)`"" } }
    Check 'its serial ports' '' { Get-VMComPort -VMName $VmName | Where-Object { $_.Path } | ForEach-Object { $_.Path } }
    Check 'devices of this PC in it' '' {
        Get-VMGpuPartitionAdapter -VMName $VmName | ForEach-Object { 'a part of the graphics card' }
        Get-VMAssignableDevice -VMName $VmName | ForEach-Object { $_.LocationPath }
    }
    Check $WholeInstall 'finished' { if ($s.Ready) { 'finished' } else { 'was not finished: -Remove, then -Install' } }
    Check $TaskStart (Format-Task $TaskStart) { Read-Task $TaskStart }
    Check $TaskWatch (Format-Task $TaskWatch) { Read-Task $TaskWatch }
    Check "the event log of the source $EventSource" 'Application' { Get-SourceLog }
    Check 'who may open its files' '' {
        Get-FileFaults $Root 'root' ''
        Get-FileFaults $SettingsFile 'file' ''
        Get-FileFaults $Copy 'file' ''
        Get-FileFaults $Dir 'folder' ''
        foreach ($f in Get-ChildItem -LiteralPath $Dir -Force) {
            $what = switch ($f.Name) { 'cuttle.vhdx' { 'disk' } 'seed.vhdx' { 'disk' } default { 'file' } }
            # -Install and -Update delete those of ssh after each command, so one can be gone since the list was made.
            try { Get-FileFaults $f.FullName $what $s.VmId } catch { if ($f.Name -notin $SshFiles -or (Test-Path -LiteralPath $f.FullName)) { throw } }
        }
    }
}

# An export puts another disk in front of the machine's own as long as it runs. Without one, that is a checkpoint.
function Format-Disk([string]$path, $vm) {
    if ($path -like '*.avhdx' -and "$($vm.OperationalStatus) $($vm.SecondaryOperationalStatus)" -match 'Export') { return "$path (an export of the machine is running: it copies the keys)" }
    return $path
}

# Test-All SETTINGS EXCEPT: prints each result, and returns how many are wrong. What can't be read is wrong.
# $script:Faults has the same for the event log.
function Test-All($s, [string[]]$except = @()) {
    $wrong = 0; $script:Faults = @()
    try { $checks = @(Get-Checks $s) } catch { $script:Faults = @("what must be can't be told: $($_.Exception.Message)"); Write-Host "  WRONG  $($script:Faults[0])"; return 1 }
    foreach ($c in $checks) {
        if ($c.Name -in $except) { continue }
        try { $got = @(& $c.Read | ForEach-Object { "$_" }) -join "`n" }
        catch { $got = "it can't be read: $($_.Exception.Message)" }
        if ($got -eq $c.Want) { Write-Host "  ok     $($c.Name)"; continue }
        $wrong++
        Write-Host "  WRONG  $($c.Name)"
        $have = @($got -split "`n" | Where-Object { $_ }); $want = @($c.Want -split "`n" | Where-Object { $_ })
        $lines = @(foreach ($l in $have) { if ($l -notin $want) { "is there:   $l" } }) + @(foreach ($l in $want) { if ($l -notin $have) { "is missing: $l" } })
        foreach ($l in $lines) { Write-Host "           $l" }
        $script:Faults += "$($c.Name): $($lines -join '; ')"
    }
    return $wrong
}

# --- What -Install refuses. Nothing here changes anything. ---

function Assert-Admin {
    $me = New-Object Security.Principal.WindowsPrincipal ([Security.Principal.WindowsIdentity]::GetCurrent())
    if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { Stop-Here 'Run this in a PowerShell that was started as administrator.' }
    if ($PSVersionTable.PSEdition -ne 'Desktop' -or -not [Environment]::Is64BitProcess) { Stop-Here 'Run this in Windows PowerShell 5.1 (64 bit), which is part of Windows, not in PowerShell 7.' }
}

function Assert-Pc {
    $os = Get-CimInstance Win32_OperatingSystem
    if ([int]$os.BuildNumber -lt 22000 -or $os.ProductType -ne 1) { Stop-Here "This is for Windows 11, and here is $($os.Caption)." }
    if ($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') { Stop-Here "This is for a PC with an Intel or AMD processor, and here is $env:PROCESSOR_ARCHITECTURE." }
    if ("$((Get-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All).State)" -ne 'Enabled') {
        Stop-Here "Hyper-V is off. Turn it on, restart Windows, then run this again:`n  Enable-WindowsOptionalFeature -Online -FeatureName Microsoft-Hyper-V-All -All`nWindows 11 Home has no Hyper-V."
    }
    if ("$((Get-Service vmms).Status)" -ne 'Running') { Stop-Here "Hyper-V's service (vmms) doesn't run. Restart Windows." }
    foreach ($c in 'Add-VMNetworkAdapterExtendedAcl', 'Add-VMNetworkAdapterAcl', 'Set-VMNetworkAdapter') {
        if (-not (Get-Command $c -ErrorAction SilentlyContinue)) { Stop-Here "This Windows has no $c, by which the machine is kept off your network. So there can be no runner here." }
    }
    foreach ($p in 'Stateful', 'Weight', 'RemotePort') {
        if (-not (Get-Command Add-VMNetworkAdapterExtendedAcl).Parameters.ContainsKey($p)) { Stop-Here "Add-VMNetworkAdapterExtendedAcl has no -$p on this Windows. So there can be no runner here." }
    }
    foreach ($p in 'ssh.exe', 'ssh-keygen.exe') {
        if (-not (Test-Path -LiteralPath (Join-Path $OpenSsh $p))) { Stop-Here "Windows's own ssh isn't installed. As administrator: Add-WindowsCapability -Online -Name OpenSSH.Client~~~~0.0.1.0" }
    }
    $faults = @(Get-FirewallFaults '')
    if ($faults) { Stop-Here "This PC's side of the machine's network can't be closed: $($faults -join '; ')." }
    $free = (New-Object IO.DriveInfo $Root.Substring(0, 1)).AvailableFreeSpace
    if ($free -lt 40GB) { Stop-Here "Drive $($Root.Substring(0, 2)) has $([int]($free / 1GB)) GB free. The machine needs 40, and can grow to 64." }
}

# Nothing of these names may be there: what isn't Cuttle's is never changed.
function Assert-Fresh {
    if (Test-Path -LiteralPath $Root) { Assert-Folders (Test-Path -LiteralPath $Dir) }
    if (Test-Path -LiteralPath $SettingsFile) { Stop-Here "$SettingsFile is there already, from an earlier -Install. To begin anew, take that away first: .\cuttle-hyperv.ps1 -Remove" }
    if (Test-Path -LiteralPath (Join-Path $Dir 'settings.json')) { Stop-Here $OtherVersion }
    if (Test-Path -LiteralPath $Dir) { Stop-Here "$Dir is there already, and isn't from an installation that is known here. Look at what is in it, then take it away first." }
    if (Test-Path -LiteralPath $Copy) { Stop-Here "$Copy is there already, and isn't from an installation that is known here. Take it away first." }
    if (@(Get-VM | Where-Object { $_.Name -eq $VmName })) { Stop-Here "There is a virtual machine `"$VmName`" that isn't Cuttle's." }
    if (@(Get-VMSwitch | Where-Object { $_.Name -eq $NetName })) { Stop-Here "There is a virtual switch `"$NetName`" that isn't Cuttle's." }
    $nat = @(Get-NetNat)
    if ($nat) { Stop-Here "This PC has the NAT `"$($nat[0].Name)`" ($($nat[0].InternalIPInterfaceAddressPrefix)) already, and Windows can have only one. Another program made it, Docker for example." }
    $k = @(Get-ScheduledTask -TaskPath '\' -ErrorAction SilentlyContinue | Where-Object { $_.TaskName -in $TaskStart, $TaskWatch })
    if ($k) { Stop-Here "Windows has a task `"$($k[0].TaskName)`" that isn't Cuttle's." }
    $log = Get-SourceLog
    if ($log -and $log -ne 'Application') { Stop-Here "Windows has a source `"$EventSource`" for its event log `"$log`", which isn't Cuttle's." }
    $r = @(Get-NetFirewallRule -Name $FirewallNames -ErrorAction SilentlyContinue)
    if ($r) { Stop-Here "Windows Firewall has a rule `"$($r[0].Name)`" that isn't Cuttle's." }
}

function Get-Sum([string]$path) { return (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash.ToLower() }

function Assert-File([string]$name, [string]$path) {
    if (-not $path) { Stop-Here "-$name is missing. The first lines of this script say what it needs." }
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { Stop-Here "-${name}: there is no file $path." }
    return (Get-Item -LiteralPath $path -Force).FullName
}

# Find-Sum LIST FILENAME: the file's line in a release's SHA256SUMS.
function Find-Sum([string]$list, [string]$file) {
    foreach ($l in $list -split "`r?`n") { if ($l -match '^([0-9a-fA-F]{64}) [ *](.+)\z' -and $Matches[2] -ceq $file) { return $Matches[1].ToLower() } }
    Stop-Here "The list of checksums has no line for $file."
}

# A key or token must arrive as it is. Windows's editors can put marks into a file that nobody sees.
function Assert-Secret([string]$name, [string]$path) {
    $b = [IO.File]::ReadAllBytes($path)
    if ($b.Length -lt 8 -or $b.Length -gt 16384) { Stop-Here "-${name}: $path has $($b.Length) bytes, which is no key." }
    foreach ($c in $b) { if (($c -lt 0x21 -or $c -gt 0x7e) -and $c -ne 10 -and $c -ne 13) { Stop-Here "-${name}: $path has a character that is in no key. Save it as plain text (ANSI or UTF-8 without BOM), with the key alone in it." } }
}

# --- ssh: the only way into the machine ---

# Invoke-Guest COMMAND: runs it as the machine's login. -InputFile goes to its input byte by byte, which a PowerShell pipe wouldn't do.
function Invoke-Guest([string]$command, [string]$inputFile = '', [int]$seconds = 60, [switch]$FirstTime, [switch]$Show) {
    if ($command.Contains('"')) { Stop-Here 'a command for the machine with a double quote in it' }
    $hosts = Join-Path $Dir 'known_hosts'; $strict = 'yes'
    if ($FirstTime) { $hosts = Join-Path $Dir 'known_hosts.try'; $strict = 'accept-new' }
    $out = Join-Path $Dir 'out.txt'; $err = Join-Path $Dir 'err.txt'
    $a = '-F NUL -T -o BatchMode=yes -o ConnectTimeout=5 -o ServerAliveInterval=15 -o ServerAliveCountMax=8 -o ClearAllForwardings=yes -o ForwardAgent=no -o ForwardX11=no ' +
        "-o IdentitiesOnly=yes -i `"$(Join-Path $Dir 'key')`" -o IdentityAgent=none -o UpdateHostKeys=no -o StrictHostKeyChecking=$strict " +
        "-o `"UserKnownHostsFile=$hosts`" -o GlobalKnownHostsFile=NUL"
    foreach ($f in $out, $err) { New-PrivateFile $f }
    $p = @{ FilePath = (Join-Path $OpenSsh 'ssh.exe'); RedirectStandardOutput = $out; RedirectStandardError = $err; NoNewWindow = $true; PassThru = $true }
    if ($inputFile) { $p.RedirectStandardInput = $inputFile } else { $a += ' -n' }
    $p.ArgumentList = "$a $Admin@$($script:Guest) `"$command`""
    $x = Start-Process @p
    [void]$x.Handle # without this Windows PowerShell has no exit code later
    $end = (Get-Date).AddSeconds($seconds); $told = Get-Date
    while (-not $x.WaitForExit(500)) {
        if ((Get-Date) -gt $end) { $x.Kill(); $x.WaitForExit(); return @{ Code = -1; Out = ''; Err = "no end after $seconds seconds" } }
        if ($Show -and ((Get-Date) - $told).TotalSeconds -ge 60) { $told = Get-Date; Say "still at work ($([int]($seconds / 60)) minutes at most)" }
    }
    $r = @{ Code = $x.ExitCode; Out = (ConvertTo-Plain (Get-Content -LiteralPath $out -Raw)); Err = (ConvertTo-Plain (Get-Content -LiteralPath $err -Raw)) }
    Remove-Item -LiteralPath $out, $err -Force
    return $r
}

function Assert-Guest([string]$what, $r) {
    if ($r.Code -ne 0) { Stop-Here "In the machine: $what failed ($($r.Code)).`n$($r.Out)`n$($r.Err)" }
    return $r.Out
}

# Send-File FILE COMMAND READ: gives the file to COMMAND, then compares its sum with that of what READ prints.
function Send-File([string]$file, [string]$sum, [string]$write, [string]$read, [int]$seconds) {
    [void](Assert-Guest "the copy of $(Split-Path -Leaf $file)" (Invoke-Guest $write -inputFile $file -seconds $seconds))
    $got = (Assert-Guest 'reading it again' (Invoke-Guest $read)).Split(' ')[0]
    if ($got -ne $sum) { Stop-Here "$(Split-Path -Leaf $file) didn't arrive whole in the machine." }
}

# The installed system answers as the login whose key is in the seed. The installer has an ssh server too, at the same
# address and with another host key, but doesn't know that login. So the host key is kept only after this.
function Wait-FirstSignIn([int]$minutes) {
    $try = Join-Path $Dir 'known_hosts.try'
    $end = (Get-Date).AddMinutes($minutes)
    while ((Get-Date) -lt $end) {
        if ("$((Get-VM -Name $VmName).State)" -ne 'Running') { Stop-Here 'The machine has gone off during the installation.' }
        New-PrivateFile $try
        $r = Invoke-Guest 'findmnt -no SOURCE,FSTYPE /' -seconds 20 -FirstTime
        if ($r.Code -eq 0 -and $r.Out -match '^/dev/sd[a-z][0-9]+\s+ext4\z') { Move-Item -LiteralPath $try -Destination (Join-Path $Dir 'known_hosts'); return }
        Start-Sleep -Seconds 5
    }
    Stop-Here "Nobody could sign in to the machine within $minutes minutes. Its screen may say why: vmconnect.exe localhost $VmName"
}

function Wait-SignIn {
    $end = (Get-Date).AddMinutes(5)
    do { Start-Sleep -Seconds 2; $r = Invoke-Guest 'true' -seconds 20 } while ($r.Code -ne 0 -and (Get-Date) -lt $end)
    [void](Assert-Guest 'signing in' $r)
}

# For -Install and -Update, while no wall is known to be open: it is asked to shut down. If the machine ignores that, Windows
# can't turn it off any more either (see Stop-AtOnce).
function Stop-Machine {
    $why = ''; $job = $null
    if ("$((Get-VM -Name $VmName).State)" -ne 'Off') { try { $job = Stop-VM -Name $VmName -Force -Confirm:$false -AsJob } catch { $why = " ($($_.Exception.Message))" } }
    $end = (Get-Date).AddMinutes(3)
    while ("$((Get-VM -Name $VmName).State)" -ne 'Off') {
        if ($why -or ($job -and "$($job.State)" -eq 'Failed') -or (Get-Date) -gt $end) { Stop-Here "The machine doesn't shut down$why. Restart Windows, which ends it." }
        Start-Sleep -Seconds 1
    }
}

# Every start of the installed machine goes this way.
function Start-Machine($s, [string[]]$except = @()) {
    if ((Test-All $s $except) -ne 0) { Stop-Here 'So the machine was not started.' }
    Start-VM -Name $VmName
}

# --- -Install ---

# Invoke-Fresh COMMANDS (no double quotes): runs them in a PowerShell of their own, with this script's functions, and returns the exit code.
# Hyper-V's commands remember a machine as this process has seen it. They don't notice that Ubuntu's installer put its
# disc out, then can't take the drive away, and what they read back could be old too.
# The copy is this script as it was read when it began: a file outside our folder could be another one by now.
function Save-Copy {
    if (Test-Path -LiteralPath $Copy) { Stop-Here "$Copy is there already." }
    New-PrivateFile $Copy
    [IO.File]::WriteAllText($Copy, $Text, [Text.Encoding]::ASCII)
}

function Invoke-Fresh([string]$commands) {
    $faults = @(Get-FileFaults $Copy 'file' '')
    if ($faults) { Stop-Here "$($faults -join '; '). It isn't run." }
    if ([IO.File]::ReadAllText($Copy) -cne $Text) { Stop-Here "$Copy isn't this script. It isn't run." }
    $c = "`$ErrorActionPreference = 'Stop'; try { . '$Copy'; $commands } catch { Write-Host `$_.Exception.Message; exit 100 }"
    if ($c.Contains('"')) { throw 'Windows would take the quotes out of this' }
    & (Join-Path $PSHOME 'powershell.exe') -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command $c | ForEach-Object { Write-Host $_ }
    return $LASTEXITCODE
}

# Remove-Installer: takes the installer's two disks out of the machine.
function Remove-Installer {
    Get-VMDvdDrive -VMName $VmName | Remove-VMDvdDrive
    Get-VMHardDiskDrive -VMName $VmName | Where-Object { $_.Path -eq $Seed } | Remove-VMHardDiskDrive
}

# Windows refuses this (84) until a new adapter has given itself an address, which takes some seconds.
function Disable-NetBios([int]$index, [int]$seconds = 60) {
    $end = (Get-Date).AddSeconds($seconds)
    while ($true) {
        $c = Get-CimInstance Win32_NetworkAdapterConfiguration -Filter "InterfaceIndex=$index"
        $r = (Invoke-CimMethod -InputObject $c -MethodName SetTcpipNetbios -Arguments @{ TcpipNetbiosOptions = [uint32]2 }).ReturnValue
        if ($r -eq 0) { return }
        if ((Get-Date) -ge $end) { Stop-Here "Windows doesn't turn off NetBIOS on its adapter on the machine's network (it answers $r)." }
        Start-Sleep -Milliseconds 500
    }
}

function New-Network($s) {
    [void](New-VMSwitch -SwitchName $NetName -SwitchType Internal)
    $s.SwitchId = "$((Get-VMSwitch -Name $NetName).Id)"; Save-Settings $s
    $a = Get-HostAdapter
    $s.AdapterId = "$($a.InterfaceGuid)".Trim('{}'); Save-Settings $s
    # The rules come first: with the bindings first, Windows asked for names there for some seconds.
    foreach ($r in Get-FirewallRules $a.Name) {
        $p = @{ Name = $r.Name; DisplayName = "Cuttle: $($r.Name)"; Direction = $r.Direction; Action = 'Block'; Profile = 'Any'; Protocol = $r.Protocol; InterfaceAlias = $r.Alias }
        if ($r.Protocol -eq 'UDP') { $p.LocalPort = $r.LocalPort; $p.RemotePort = $r.RemotePort }
        [void](New-NetFirewallRule @p)
    }
    foreach ($b in Get-NetAdapterBinding -Name $a.Name -AllBindings) {
        if ($b.Enabled -and $b.ComponentID -notin $BindingsKept) { Disable-NetAdapterBinding -Name $a.Name -ComponentID $b.ComponentID -AllBindings }
    }
    $still = @(Get-ExtraBindings)
    if ($still) { Stop-Here "Windows keeps this bound to its adapter on the machine's network: $($still -join ', '). So there can be no runner here." }
    Disable-NetBios $a.ifIndex
    [void](New-NetIPAddress -IPAddress $s.HostAddress -PrefixLength 29 -InterfaceIndex $a.ifIndex)
    [void](New-NetNat -Name $NetName -InternalIPInterfaceAddressPrefix $s.Prefix)
}

function New-Key {
    $key = Join-Path $Dir 'key'
    $p = Start-Process -FilePath (Join-Path $OpenSsh 'ssh-keygen.exe') -ArgumentList "-q -t ed25519 -N `"`" -C $Admin -f `"$key`"" -NoNewWindow -Wait -PassThru
    if ($p.ExitCode -ne 0) { Stop-Here "ssh-keygen failed ($($p.ExitCode))." }
    # It gives both files to the person who runs this. Their other programs aren't administrators.
    foreach ($f in $key, "$key.pub") {
        # One for each file: .NET writes such an object only once, and does nothing with it the second time.
        $sec = New-Object Security.AccessControl.FileSecurity
        $sec.SetSecurityDescriptorSddlForm($PrivateFile)
        [IO.File]::SetAccessControl($f, $sec)
    }
    return (Get-Content -LiteralPath "$key.pub" -Raw).Trim()
}

# Set-Blanks TEXT VALUES: fills in what stands between @ signs. None may be left.
function Set-Blanks([string]$text, [hashtable]$values) {
    foreach ($k in $values.Keys) { $text = $text.Replace("@$k@", $values[$k]) }
    if ($text -cmatch '@[A-Z]+@') { Stop-Here "autoinstall.yaml has a blank that this script doesn't know: $($Matches[0])." }
    return $text.Replace("`r", '')
}

# A small disk from which Ubuntu's installer reads its answers. The machine keeps a copy, so no secret is on it.
function New-Seed([string]$text) {
    [void](New-VHD -Path $Seed -SizeBytes 64MB -Dynamic)
    try {
        $d = Mount-VHD -Path $Seed -Passthru | Get-Disk
        $d | Initialize-Disk -PartitionStyle MBR
        $p = $d | New-Partition -UseMaximumSize -AssignDriveLetter
        [void]($p | Format-Volume -FileSystem FAT32 -NewFileSystemLabel CIDATA -Confirm:$false)
        $utf8 = New-Object Text.UTF8Encoding $false
        $files = @{ 'user-data' = $text; 'meta-data' = "instance-id: cuttle-$([guid]::NewGuid())`nlocal-hostname: cuttle`n" }
        foreach ($f in $files.Keys) { [IO.File]::WriteAllText("$($p.DriveLetter):\$f", $files[$f], $utf8) }
    } finally { Dismount-VHD -Path $Seed }
    # FAT knows no access lists, so until here every program on this PC could write there too, and the installer does what
    # it reads. Now the file is in our folder, and nobody can write to what is mounted to be read only.
    try {
        $p = @(Mount-VHD -Path $Seed -ReadOnly -Passthru | Get-Disk | Get-Partition)
        if ($p.Count -ne 1 -or "$($p[0].DriveLetter)" -notmatch '^[A-Z]\z') { Stop-Here "$Seed can't be read back." }
        $faults = @(Get-SeedFaults "$($p[0].DriveLetter):\" $files)
        if ($faults) { Stop-Here "Another program on this PC has written to the disk with the installer's answers: $($faults -join '; '). The machine was not made." }
    } finally { Dismount-VHD -Path $Seed }
}

# Get-SeedFaults FOLDER FILES: what isn't exactly as it was written. Windows makes the folder System Volume Information
# on each new volume. The installer doesn't look into it.
function Get-SeedFaults([string]$folder, [hashtable]$files) {
    $there = @(Get-ChildItem -LiteralPath $folder -Force)
    foreach ($i in $there) {
        if ($i.PSIsContainer) { if ($i.Name -ne 'System Volume Information') { "a folder $(ConvertTo-Plain $i.Name)" } }
        elseif ($i.Name -cnotin $files.Keys) { "a file $(ConvertTo-Plain $i.Name)" }
        elseif ([Convert]::ToBase64String([IO.File]::ReadAllBytes($i.FullName)) -cne [Convert]::ToBase64String((New-Object Text.UTF8Encoding $false).GetBytes($files[$i.Name]))) { "$($i.Name) is another" }
    }
    foreach ($f in $files.Keys) { if ($f -cnotin @($there | ForEach-Object { $_.Name })) { "$f is missing" } }
}

function New-Machine($s, [string]$isoPath) {
    [void](New-VHD -Path $Disk -SizeBytes 64GB -Dynamic -BlockSizeBytes 1MB)
    [void](New-VM -Name $VmName -Generation 2 -MemoryStartupBytes 6GB -VHDPath $Disk -SwitchName $NetName)
    $s.VmId = "$((Get-VM -Name $VmName).Id)"; Save-Settings $s
    Set-VM -Name $VmName -StaticMemory -ProcessorCount 2 -CheckpointType Disabled -AutomaticCheckpointsEnabled $false -AutomaticStartAction Nothing -AutomaticStopAction ShutDown
    Set-VMNetworkAdapter -VMName $VmName -DhcpGuard On -RouterGuard On -MacAddressSpoofing Off
    Set-VMProcessor -VMName $VmName -ExposeVirtualizationExtensions $false
    foreach ($i in Get-VMIntegrationService -VMName $VmName) { if ($i.Id.Split('\')[-1] -in $ServicesOff) { Disable-VMIntegrationService -VMIntegrationService $i } else { Enable-VMIntegrationService -VMIntegrationService $i } }
    foreach ($r in Get-Rules $s) {
        $p = @{ VMName = $VmName; Direction = $r.Direction; Action = $r.Action; Weight = $r.Weight }
        foreach ($k in 'RemoteIPAddress', 'LocalPort', 'RemotePort', 'Protocol') { if ($r.$k -ne 'ANY') { $p[$k] = $r.$k } }
        if ($r.Stateful) { $p.Stateful = $true }
        Add-VMNetworkAdapterExtendedAcl @p
    }
    # The empty disk is tried first and falls through to the DVD, once.
    Add-VMHardDiskDrive -VMName $VmName -Path $Seed
    Add-VMDvdDrive -VMName $VmName -Path $isoPath
    $first = Get-VMHardDiskDrive -VMName $VmName | Where-Object { $_.Path -eq $Disk }
    Set-VMFirmware -VMName $VmName -EnableSecureBoot On -SecureBootTemplate MicrosoftUEFICertificateAuthority -BootOrder $first, (Get-VMDvdDrive -VMName $VmName)
}

# The rules act some seconds after they are set, so they are tried from inside too, before anything of Cuttle's is there.
function Test-FromInside {
    $try = "timeout 4 bash -c 'exec 3<>/dev/tcp/{0}/{1}' 2>/dev/null; echo `$?"
    # The control: its own ssh server answers it.
    if ((Assert-Guest 'a look at the network' (Invoke-Guest ($try -f $script:Guest, 22) -seconds 30)) -ne '0') { Stop-Here "What the machine can reach can't be tried from inside." }
    foreach ($a in Get-NetIPAddress -AddressFamily IPv4 | Where-Object { $_.IPAddress -notlike '127.*' } | ForEach-Object { $_.IPAddress }) {
        foreach ($port in 135, 445) {
            $code = Assert-Guest 'a look at the network' (Invoke-Guest ($try -f $a, $port) -seconds 30)
            if ($code -notin '1', '124') { Stop-Here "The machine can reach this PC at $a, port $port (or the try says nothing: $code). It is stopped." }
        }
    }
}

# Get-Release ARCHIVE SUMS: the checksum of the archive, if it is a release's and whole.
function Get-Release([string]$archivePath, [string]$sumsPath) {
    $f = Split-Path -Leaf $archivePath
    if ($f -notmatch '^cuttle_[A-Za-z0-9._+-]+_linux_amd64\.tar\.gz\z') { Stop-Here "-Archive must be a release's cuttle_<version>_linux_amd64.tar.gz, and is $f." }
    $sum = Find-Sum (Get-Content -LiteralPath $sumsPath -Raw) $f
    if ((Get-Sum $archivePath) -ne $sum) { Stop-Here "$f isn't the file that the list of checksums means. Get it again." }
    return $sum
}

function Install-Cuttle($s, [string]$archivePath, [string]$archiveSum, [string[]]$except = @()) {
    $f = Split-Path -Leaf $archivePath
    Say 'copying cuttle into the machine'
    Send-File $archivePath $archiveSum "cat > $f" "sha256sum $f" 600
    [void](Assert-Guest 'unpacking cuttle' (Invoke-Guest "tar -xzf $f cuttle && rm $f && ./cuttle guest-setup > guest-setup.sh"))
    $ca = if ($s.OwnCa) { ' own-ca' } else { '' }
    $line = "sudo sh guest-setup.sh hyperv $($s.Server) $($s.Mode) $($s.CuttleAddress) $($s.Resolver)$ca"
    for ($n = 1; $n -le 3; $n++) {
        Say 'setting up the inside of the machine (cuttle guest-setup), which takes some minutes'
        $r = Invoke-Guest $line -seconds 3600 -Show
        if ($r.Code -ne 3) { break }
        Say 'it asks for a restart of the machine'
        Stop-Machine; Start-Machine $s $except; Wait-SignIn
    }
    [void](Assert-Guest 'cuttle guest-setup' $r)
}

# Start-Runner VERB: start or restart. Shows what the runner says then.
function Start-Runner([string]$verb) {
    [void](Assert-Guest 'starting the runner' (Invoke-Guest "sudo systemctl --user -M cuttle@ $verb cuttle-runner"))
    Start-Sleep -Seconds 20
    $r = Invoke-Guest 'sudo journalctl -q --no-pager -o cat -n 5 _SYSTEMD_USER_UNIT=cuttle-runner.service; sudo systemctl --user -M cuttle@ is-active cuttle-runner'
    Write-Host "`nWhat the runner says:`n$($r.Out)`n"
    if ($r.Code -ne 0) { Stop-Here (Get-RunnerFault $r.Out) }
}

function Send-Secret([string]$file, [string]$name) {
    $sudo = "sudo -H -u cuttle sh -c 'umask 077; mkdir -p ~/.config/cuttle; cat"
    Send-File $file (Get-Sum $file) "$sudo > ~/.config/cuttle/$name'" "sudo -H -u cuttle sh -c 'sha256sum ~/.config/cuttle/$name'" 60
}

function Invoke-Install {
    Assert-Admin
    # What was given.
    $u = Read-Server $Server
    if (-not (Test-Address $CuttleAddress)) { Stop-Here "-CuttleAddress must be the IPv4 address of one machine, such as 192.0.2.7, and is `"$CuttleAddress`"." }
    if (-not (Test-Address $Resolver)) { Stop-Here "-Resolver must be the IPv4 address of one machine, such as 192.0.2.1, and is `"$Resolver`"." }
    if ($u.Name -match '^[0-9.]+\z' -and $u.Name -ne $CuttleAddress) { Stop-Here "Cuttle's address is $($u.Name) in -Server and $CuttleAddress in -CuttleAddress." }
    foreach ($p in $Deny) {
        $q = $p.Split('/')
        if ($q.Count -ne 2 -or -not (Test-Address $q[0]) -or $q[1] -notmatch '^([89]|[12][0-9]|3[0-2])\z') { Stop-Here "-Deny: `"$p`" is no network such as 203.0.113.0/24, of 8 bits or more." }
    }
    $isoPath = Assert-File 'Iso' $Iso
    $archivePath = Assert-File 'Archive' $Archive
    $sumsPath = Assert-File 'Sums' $Sums
    $tokenPath = Assert-File 'TokenFile' $TokenFile
    $keyPath = Assert-File 'KeyFile' $KeyFile
    Assert-Secret 'TokenFile' $tokenPath
    Assert-Secret 'KeyFile' $keyPath
    $rootPath = ''
    if ($RootCert) { $rootPath = Assert-File 'RootCert' $RootCert }
    $yaml = Get-Content -LiteralPath (Assert-File 'Install: autoinstall.yaml, which belongs beside this script' (Join-Path $PSScriptRoot 'autoinstall.yaml')) -Raw
    if ($env:SSH_CONNECTION) { Write-Warning "You run this over ssh. Windows's ssh hangs there when it copies a big file. Run it in a window on the PC itself." }

    # What is here.
    Assert-Pc
    Assert-Fresh
    $reach = @(Get-Reach)
    $wide = @($reach | Where-Object { [int]$_.Split('/')[1] -lt 8 -and -not (Test-Covered $_ $AlwaysDenied) })
    if ($wide) { Stop-Here "This PC sends most of the internet another way ($($wide -join ', ')), as with a VPN that is on. With it the machine's way can't be told from your network's. Turn it off, then run this again." }
    $s = [pscustomobject]@{ Version = $SettingsVersion; Server = $Server; CuttleAddress = $CuttleAddress; Port = $u.Port; Resolver = $Resolver; Mode = $Mode; OwnCa = [bool]$RootCert
        Prefix = ''; HostAddress = ''; GuestAddress = ''; Denied = @(); SwitchId = ''; AdapterId = ''; VmId = ''; MadeRoot = -not (Test-Path -LiteralPath $Root); MadeSource = $false
        Ready = $false } # until both tasks are there
    $taken = $reach + $Deny + "$CuttleAddress/32", "$Resolver/32"
    foreach ($p in $Places) {
        if (-not (@($taken | Where-Object { Test-Overlap $_ $p }))) { $s.Prefix = $p; break }
        Say "$p is in use here"
    }
    if (-not $s.Prefix) { Stop-Here "This PC's network uses all of $($Places -join ', '), so there is no place for the machine's own." }
    $at = Get-Ends $s.Prefix
    $s.HostAddress = $at.Host; $s.GuestAddress = $at.Guest
    $script:Guest = $s.GuestAddress
    # What the networks above don't close already: the plant can have public numbers.
    $s.Denied = @($AlwaysDenied) + @(Get-Uncovered ($reach + $Deny) $AlwaysDenied)
    [void]@(Get-Rules $s)
    # As they are read later: what -Remove would refuse then must not be written now.
    Assert-Settings (ConvertTo-Json $s | ConvertFrom-Json)

    Say "checking the files, which takes some minutes for Ubuntu's image"
    $sum = Get-Release $archivePath $sumsPath
    # Held open until the installation is over: nobody can write to it meanwhile.
    $held = [IO.File]::Open($isoPath, 'Open', 'Read', 'Read')
    try {
        if ((Get-FileHash -InputStream $held -Algorithm SHA256).Hash -ne $IsoSum) { Stop-Here "$isoPath isn't $IsoName as Ubuntu made it (another sha256)." }

        Say "making $Dir, and the network $($s.Prefix)"
        if ($s.MadeRoot) { New-PrivateFolder $Root }
        # The check of the image took minutes, in which any account could make that folder.
        Assert-Folders $false
        try { Enter-Lock 0; Assert-Fresh }
        catch {
            # So far there is only that folder, with the lock in it.
            Exit-Lock
            if ($s.MadeRoot) { try { Remove-EmptyFolder $Root } catch { Say "the empty folder $Root is left" } }
            throw
        }
        # From here on -Remove has something to take away.
        $script:Changed = $true
        Save-Settings $s
        New-PrivateFolder $Dir
        Assert-Folders $true
        Save-Copy
        if (-not (Get-SourceLog)) { New-EventLog -LogName Application -Source $EventSource; $s.MadeSource = $true; Save-Settings $s }
        New-Network $s
        $pub = New-Key
        New-Seed (Set-Blanks $yaml @{ GUEST = $s.GuestAddress; HOST = $s.HostAddress; RESOLVER = $s.Resolver; PUBKEY = $pub })
        Say 'making the virtual machine'
        New-Machine $s $isoPath
        Say 'its settings, read back:'
        if ((Invoke-Fresh "exit (Test-All (Read-Settings) 'its disks', 'its DVD drives', '$($NotYet -join "', '")', '$TaskWatch')") -ne 0) { Stop-Here 'So the machine was not started.' }
        Start-VM -Name $VmName
        Write-Host @"

The machine's window opens now. In about 2 minutes it asks:

    Continue with autoinstall? (yes|no)

Type yes there and press Enter. Type nothing before that question. The rest takes some 5 minutes and needs nobody.
If no window opens: Hyper-V Manager, "$VmName", Connect.

"@
        try { Start-Process -FilePath (Join-Path ([Environment]::SystemDirectory) 'vmconnect.exe') -ArgumentList "localhost $VmName" } catch { Say "its window can't be opened from here" }
        Wait-FirstSignIn 60
        Say 'Ubuntu is installed'
        [void](Invoke-Guest 'cloud-init status --wait' -seconds 600)
        Stop-Machine
        if ((Invoke-Fresh 'Remove-Installer; exit 0') -ne 0) { Stop-Here "The installer's disks can't be taken out of the machine." }
        Remove-Item -LiteralPath $Seed -Force
    } finally { $held.Dispose() }

    # From here on the machine is as it stays. The task that starts it comes only when its inside is set up.
    New-Task $TaskWatch
    Say 'the settings, read back without the installer:'
    if ((Invoke-Fresh "exit (Test-All (Read-Settings) '$($NotYet -join "', '")')") -ne 0) { Stop-Here 'So the machine was not started again.' }
    Start-VM -Name $VmName
    Wait-SignIn
    try { Test-FromInside }
    catch {
        # A wall is open: turned off, not asked.
        $why = $_.Exception.Message
        try { foreach ($v in @(Get-On $s.VmId)) { Stop-AtOnce $v } }
        catch { Stop-Here "$why`nThe machine must be off, and Windows doesn't turn it off ($($_.Exception.Message)). Restart Windows, which ends it." }
        throw
    }
    Install-Cuttle $s $archivePath $sum $NotYet
    New-Task $TaskStart
    if ((Read-Task $TaskStart) -ne (Format-Task $TaskStart)) { Stop-Here "Windows has the task $TaskStart in another way than it was made: $(Read-Task $TaskStart)" }
    $s.Ready = $true; Save-Settings $s
    Say "handing over the runner's token and the $(Get-SecretName $Mode)"
    $script:Handed = "$tokenPath and $keyPath"
    Send-Secret $tokenPath 'runner-token'
    Send-Secret $keyPath $(if ($Mode -eq 'subscription') { 'claude-token' } else { 'anthropic-key' })
    if ($rootPath) { Send-Secret $rootPath 'root.crt' }
    Start-Runner 'start'
    Say "done. Now delete $tokenPath and $keyPath from this PC."
    Say 'the machine starts when Windows is restarted, from now on. If a setting on this PC changes, it is taken down, and the event log "Application" says why.'
}

function Get-RunnerFault([string]$said) {
    if ($said -match "holds no runner token|doesn't take this runner's token") { return "The runner does not run, and only its token is wrong: the lines above say how. A token can't be handed over alone: -Remove, then -Install with one that is right." }
    return 'The runner does not run. The lines above say why.'
}

# What the runner signs in to Anthropic with, by -Mode.
function Get-SecretName([string]$mode) { if ($mode -eq 'subscription') { 'Claude token' } else { 'Anthropic API key' } }

# What to do after an installation that failed.
function Get-WayOut {
    if ($script:Handed) { "the machine is still on, with the runner's token and the $(Get-SecretName $Mode) in it. Now delete $script:Handed from this PC." }
    if ($script:Changed) { 'the installation is not complete. Take away what is there, then begin anew: .\cuttle-hyperv.ps1 -Remove' }
    else { 'nothing on this PC was changed.' }
}

# --- -Verify ---

function Invoke-Verify {
    Assert-Admin
    if (-not (Test-Installed)) { Stop-Here 'There is no machine of Cuttle on this PC.' }
    $s = Read-Settings
    $wrong = Test-All $s
    if ($wrong) { Stop-Here "$wrong of these are not as they must be. Turn the machine off until that is put right: Stop-VM $VmName -TurnOff" }
    Say 'every setting is as it must be'
    Say (Get-LastLook)
}

# When the task that watches last ran. For a person to read: it is no setting, so nothing depends on it.
function Get-LastLook {
    try { $t = (Get-ScheduledTaskInfo -TaskName $TaskWatch -TaskPath '\').LastRunTime } catch { return "when $TaskWatch last ran can't be told: $($_.Exception.Message)" }
    if (-not $t -or $t.Year -lt 2020) { return "$TaskWatch has not run yet" }
    $l = "$TaskWatch last ran at $($t.ToString('yyyy-MM-dd HH:mm'))"
    if (((Get-Date) - $t).TotalMinutes -gt 20) { $l += '. That is more than 20 minutes ago, and it should run every 10' }
    return $l
}

# --- -Start and -Watch ---

$StaysOff = "It stays off until Windows is restarted or somebody runs, as administrator: powershell -ExecutionPolicy Bypass -File $Copy -Start"

# Our machine, also when the settings can't be read: whichever has our disk, and any of its name whose disks can't be read.
function Get-OurMachines([string]$id) {
    foreach ($v in @(Get-VM)) {
        if ($id -and "$($v.Id)" -eq $id) { $v; continue }
        try { $d = @(Get-VMHardDiskDrive -VM $v | ForEach-Object { $_.Path }) } catch { if ($v.Name -eq $VmName) { $v }; continue }
        if ($Disk -in $d) { $v }
    }
}

# Turned off at once, and never asked to shut down: a wall may be open, and a machine that was taken over needn't obey. The
# request would do harm too: while a machine ignores one, Hyper-V refuses to turn it off. If somebody else has asked it just
# now it may still go by itself, so this tries for some seconds.
function Stop-AtOnce($v) {
    $end = (Get-Date).AddSeconds(20)
    while ($true) {
        $why = ''
        try { Stop-VM -VM $v -TurnOff -Force -Confirm:$false } catch { $why = ": $($_.Exception.Message -replace '\s+', ' ')" }
        $state = "$((Get-VM | Where-Object { "$($_.Id)" -eq "$($v.Id)" }).State)"
        if ($state -eq 'Off') { return }
        if ((Get-Date) -ge $end) { Stop-Here "it is still $state$why" }
        Start-Sleep -Seconds 1
    }
}

# Stop-Ours MACHINES REASONS: takes each down and logs it. Returns how many are still on.
function Stop-Ours($machines, [string[]]$why) {
    $left = 0; $reasons = "`n" + ($why -join "`n")
    foreach ($v in $machines) {
        try { Stop-AtOnce $v; Write-Happening 3 "The virtual machine $VmName was turned off, because something is not as it must be. $StaysOff$reasons" }
        catch { $left++; Write-Happening 4 "The virtual machine $VmName must be off, and Windows doesn't turn it off ($($_.Exception.Message)). Restart Windows, which ends it. Until then this is tried again every 10 minutes.$reasons" }
    }
    return $left
}

function Test-On($v) { return "$($v.State)" -notin 'Off', 'Saved' }

function Get-On([string]$id) { return @(Get-OurMachines $id | Where-Object { Test-On $_ }) }

function Invoke-Start {
    Assert-Admin
    $id = ''
    try {
        Assert-Folders $false
        Enter-Lock $LockSeconds
        $s = Read-Settings; $id = $s.VmId
        # Windows has just started: its services and its network need a while, and until then a setting can look wrong. But a
        # machine that is on already gets one more look, as from -Watch.
        $end = (Get-CimInstance Win32_OperatingSystem).LastBootUpTime.AddMinutes(10)
        for ($looks = 1; ($wrong = Test-All $s) -ne 0; $looks++) {
            try { $on = @(Get-On $id) } catch { $on = @() } # Hyper-V may not answer yet. Below it must
            if ($on) { if ($looks -ge 2) { break } } elseif ((Get-Date) -ge $end) { break }
            Say 'looking again in 10 seconds'
            Start-Sleep -Seconds 10
        }
        $on = @(Get-On $id)
        if ($wrong) {
            if ($on) { [void](Stop-Ours $on $script:Faults) }
            Stop-Here "$wrong settings are not as they must be:`n$($script:Faults -join "`n")"
        }
        if ($on) { Say 'the machine is on already, and every setting is as it must be'; return }
        $fault = ''
        try { Start-VM -Name $VmName } catch { $fault = $_.Exception.Message }
        $state = "$((Get-VM -Name $VmName).State)"
        if ($fault -or $state -ne 'Running') {
            # Not started, but not off either: it can be paused, for want of room on the drive.
            $why = "Hyper-V did not start it as it should. It is $state. $fault"
            $on = @(Get-On $id)
            if ($on) { [void](Stop-Ours $on @($why)) }
            Stop-Here $why
        }
        Write-Happening 1 "The virtual machine $VmName was started. Every setting is as it must be."
    } catch {
        $why = $_.Exception.Message
        try { $on = @(Get-On $id) } catch { $on = $null }
        if ($null -eq $on) { $what = "The virtual machine $VmName was not started. Whether it is on can't be told." }
        elseif ($on) { $what = "The virtual machine $VmName was not started by this run, and it is on. $TaskWatch looks at it within 10 minutes." }
        else { $what = "The virtual machine $VmName was not started. $StaysOff" }
        Write-Happening 2 "$what`n$why"
        throw
    }
}

# Every 10 minutes. It only ever takes the machine down. Whatever it can't read counts as wrong.
function Invoke-Watch {
    Assert-Admin
    $script:Logged = $false
    try { Watch-Machine }
    catch { if (-not $script:Logged) { Write-Happening 4 "$($_.Exception.Message) This is tried again within 10 minutes." }; throw }
}

function Watch-Machine {
    $why = @(); $id = ''; $s = $null
    # In a folder that somebody else may have changed, nothing is opened, not even the lock.
    try { Assert-Folders $false } catch { $why = @("the settings can't be read: $($_.Exception.Message)") }
    if (-not $why) {
        # What it can wait for is -Install, -Start, -Update or -Remove. None of them opens anything while the machine is on, so after the wait it looks all the same.
        try { Enter-Lock 0 }
        catch {
            Write-Happening 5 "Another run of cuttle-hyperv.ps1 is at work. This round waits for it, $LockSeconds seconds at most, and looks then in any case."
            try { Enter-Lock $LockSeconds } catch { Say 'it is still at work' }
        }
        try { $s = Read-Settings; $id = $s.VmId } catch { $why = @("the settings can't be read: $($_.Exception.Message)") }
    }
    try { $on = @(Get-On $id) }
    catch { Stop-Here "It can't be told whether the virtual machine $VmName is on, so it can't be stopped: $($_.Exception.Message). $($why -join '; ')" }
    if (-not $on) { return }
    if (-not $why) {
        # -Install makes that task last, and then its mark, when the machine has been on for a while.
        $except = @(if (-not $s.Ready) { $NotYet })
        if ((Test-All $s $except) -eq 0) { return }
        # Once more: a question that Windows didn't answer this time shouldn't end the work of hours.
        Start-Sleep -Seconds 10
        if ((Test-All $s $except) -eq 0) { return }
        $why = $script:Faults
    }
    # Each that can't be stopped has its own line in the log already.
    if ((Stop-Ours $on $why) -ne 0) { $script:Logged = $true; Stop-Here 'The machine is still on.' }
}

# --- -Update ---

# The tasks run the copy, so it becomes this script.
function Update-Copy { if ([IO.File]::ReadAllText($Copy) -cne $Text) { Set-PrivateFile $Copy $Text } }

function Invoke-Update {
    Assert-Admin
    if (-not (Test-Installed)) { Stop-Here 'There is no machine of Cuttle on this PC.' }
    $archivePath = Assert-File 'Archive' $Archive
    $sumsPath = Assert-File 'Sums' $Sums
    if ($env:SSH_CONNECTION) { Write-Warning "You run this over ssh. Windows's ssh hangs there when it copies a big file. Run it in a window on the PC itself." }
    [void](Read-Settings)
    $sum = Get-Release $archivePath $sumsPath
    Enter-Lock $LockSeconds
    $s = Read-Settings # again: another run may have changed them until now
    $script:Guest = $s.GuestAddress
    if ((Test-All $s) -ne 0) { Stop-Here 'So nothing was updated.' }
    Update-Copy
    if (-not (Test-On (Get-VM -Name $VmName))) { Say 'starting the machine'; Start-VM -Name $VmName }
    Wait-SignIn
    Install-Cuttle $s $archivePath $sum
    Say 'restarting the runner, which ends a request that it works on: Cuttle gives that to a runner again'
    Start-Runner 'restart'
    Say 'done'
}

# --- -Remove ---

# Get-Remains SETTINGS: what is Cuttle's here, and what only has its name, in the order in which it is taken away. Hyper-V
# lets several machines and switches have one name, and its commands take all of a name, so each is told by its number.
function Get-Remains($s) {
    $mine = @(); $not = @(); $inUse = $false; $changed = $false; $ours = @(); $vms = @()
    foreach ($v in Get-VM | Where-Object { $_.Name -eq $VmName }) {
        $d = @(Get-VMHardDiskDrive -VM $v | ForEach-Object { $_.Path })
        $elsewhere = @($d | Where-Object { (Split-Path $_) -ne $Dir })
        if (($s.VmId -and "$($v.Id)" -ne $s.VmId) -or (-not $s.VmId -and ($elsewhere -or -not $d))) { $not += "the virtual machine $VmName ($($v.Id)), another one of that name" }
        else {
            $ours += "$($v.Id)"
            $vms += @{ Kind = 'vm'; Id = "$($v.Id)"; Text = "the virtual machine $VmName ($($v.State))" }
            foreach ($e in $elsewhere) { $not += "the disk $e, which was attached to it" }
        }
    }
    # The task that watches the machine goes only after it.
    $tasks = @(Get-ScheduledTask -TaskPath '\' -ErrorAction SilentlyContinue | ForEach-Object { $_.TaskName })
    if ($TaskStart -in $tasks) { $mine += @{ Kind = 'task'; Id = $TaskStart; Text = "the task $TaskStart" } }
    $mine += $vms
    if ($TaskWatch -in $tasks) { $mine += @{ Kind = 'task'; Id = $TaskWatch; Text = "the task $TaskWatch" } }
    $switches = @()
    foreach ($w in Get-VMSwitch | Where-Object { $_.Name -eq $NetName }) {
        $others = @(Get-VMNetworkAdapter -VMName * | Where-Object { "$($_.SwitchId)" -eq "$($w.Id)" -and "$($_.VMId)" -notin $ours } | ForEach-Object { $_.VMName })
        if ($s.SwitchId -and "$($w.Id)" -eq $s.SwitchId -and "$($w.SwitchType)" -ne 'Internal') { $changed = $true; $not += "the virtual switch $NetName, which somebody has made $($w.SwitchType), with its NAT and its firewall rules" }
        elseif (($s.SwitchId -and "$($w.Id)" -ne $s.SwitchId) -or "$($w.SwitchType)" -ne 'Internal') { $not += "the virtual switch $NetName ($($w.Id))" }
        elseif ($others) { $inUse = $true; $not += "the virtual switch $NetName, which $($others -join ', ') uses, with its NAT and its firewall rules" }
        else { $switches += @{ Kind = 'switch'; Id = "$($w.Id)"; Text = "the virtual switch $NetName, with this PC's address $($s.HostAddress)" } }
    }
    # A switch that stays keeps this PC's address on it, so what closes this PC there stays too. And the rules go after it.
    $stays = $inUse -or $changed
    if (-not $stays) {
        foreach ($n in Get-NetNat | Where-Object { $_.Name -eq $NetName }) {
            if ($n.InternalIPInterfaceAddressPrefix -eq $s.Prefix) { $mine += @{ Kind = 'nat'; Text = "the NAT $NetName ($($s.Prefix))" } } else { $not += "the NAT $NetName, which is for $($n.InternalIPInterfaceAddressPrefix)" }
        }
        $mine += $switches
        foreach ($r in @(Get-NetFirewallRule -Name $FirewallNames -ErrorAction SilentlyContinue)) {
            $on = ($r | Get-NetFirewallInterfaceFilter).InterfaceAlias -join ','
            # Windows shows the adapter's number in place of its name when the adapter is gone, as after a removal that was cut off.
            if ($on -eq "vEthernet ($NetName)" -or ($s.AdapterId -and $on.Trim('{}') -eq $s.AdapterId)) { $mine += @{ Kind = 'rule'; Id = $r.Name; Text = "the firewall rule $($r.Name)" } } else { $not += "the firewall rule $($r.Name), which is for $on" }
        }
    }
    $strange = @(if (Test-Path -LiteralPath $Dir) { Get-ChildItem -LiteralPath $Dir -Force | Where-Object { $_.Name -notin $OurFiles -or $_.PSIsContainer } })
    foreach ($f in $strange) { $not += $f.FullName }
    # Such a switch is Cuttle's all the same: the settings, by which the next run knows it, stay too.
    $mine += @{ Kind = 'files'; Keep = $stays; Text = "$Dir, with the machine's disk, its keys and tokens, and $Copy$(if (-not $stays) { ", and $SettingsFile" })" }
    return @{ Mine = $mine; Not = $not; InUse = $inUse; Changed = $changed }
}

# What a list of them stands for, to compare two. Without the machine's state, which may change.
function Format-Remains($r) { return (@($r.Mine | ForEach-Object { "$($_['Kind']) $($_['Id']) $($_['Keep'])" }) + '' + $r.Not) -join "`n" }

function Remove-One($item, $s) {
    switch ($item.Kind) {
        'vm' {
            foreach ($v in @(Get-VM | Where-Object { "$($_.Id)" -eq $item.Id })) {
                Remove-VM -VM $v -Force
            }
            if (@(Get-VM | Where-Object { "$($_.Id)" -eq $item.Id })) { Stop-Here 'it is still there' }
        }
        'task' { Unregister-ScheduledTask -TaskName $item.Id -TaskPath '\' -Confirm:$false }
        'rule' { Remove-NetFirewallRule -Name $item.Id }
        'nat' { Remove-NetNat -Name $NetName -Confirm:$false }
        'switch' {
            foreach ($w in @(Get-VMSwitch | Where-Object { "$($_.Id)" -eq $item.Id })) { Remove-VMSwitch -VMSwitch $w -Force }
            if (@(Get-VMSwitch | Where-Object { "$($_.Id)" -eq $item.Id })) { Stop-Here 'it is still there' }
        }
        'files' {
            # Hyper-V keeps the machine's settings and state elsewhere, under its number.
            if ($s.VmId -and (Test-Path -LiteralPath $HyperVFiles)) {
                $left = @(Get-ChildItem -LiteralPath $HyperVFiles -Recurse -Force | Where-Object { $_.BaseName -eq $s.VmId })
                foreach ($f in $left) { if (Test-Path -LiteralPath $f.FullName) { Remove-Item -LiteralPath $f.FullName -Recurse -Force } }
            }
            if (Test-Path -LiteralPath $Seed) { if ((Get-VHD -Path $Seed).Attached) { Dismount-VHD -Path $Seed } }
            # The settings last: if something fails, this can run again.
            foreach ($f in @($OurFiles | ForEach-Object { Join-Path $Dir $_ }) + $Copy + "$Copy.new" + "$SettingsFile.new") { if (Test-Path -LiteralPath $f -PathType Leaf) { Remove-Item -LiteralPath $f -Force } }
            if (-not $item.Keep) {
                if ($s.MadeSource) { Remove-EventLog -Source $EventSource -ErrorAction SilentlyContinue }
                if (Test-Path -LiteralPath $SettingsFile -PathType Leaf) { Remove-Item -LiteralPath $SettingsFile -Force }
            }
            Exit-Lock # its file is in the folder that goes now
            foreach ($d in $Dir, $Root) {
                if ($d -eq $Root -and -not $s.MadeRoot) { continue }
                Remove-EmptyFolder $d
            }
        }
    }
}

function Invoke-Remove {
    Assert-Admin
    if (-not (Test-Installed)) { Stop-Here "$SettingsFile isn't there, so nothing on this PC is known to be Cuttle's." }
    $r = Get-Remains (Read-Settings)
    Write-Host "This is deleted, and can't be brought back:"
    foreach ($m in $r.Mine) { Write-Host "  $($m.Text)" }
    if ($r.Not) { Write-Host "This isn't Cuttle's, or not known to be, and stays:"; foreach ($n in $r.Not) { Write-Host "  $n" } }
    if (-not $Yes -and (Read-Host 'Type yes to delete it') -cne 'yes') { Stop-Here 'Nothing was deleted.' }
    # Only now: the task that watches the machine would wait as long as nobody answers.
    Enter-Lock $LockSeconds
    $shown = Format-Remains $r
    $s = Read-Settings; $r = Get-Remains $s
    if ((Format-Remains $r) -cne $shown) { Stop-Here 'What is there has changed since that list. Nothing was deleted. Run -Remove again.' }
    # Nothing goes while the machine is on.
    foreach ($m in $r.Mine | Where-Object { $_.Kind -eq 'vm' }) {
        foreach ($v in @(Get-VM | Where-Object { "$($_.Id)" -eq $m.Id -and (Test-On $_) })) {
            try { Stop-AtOnce $v } catch { Stop-Here "Windows doesn't turn off the virtual machine $VmName ($($_.Exception.Message)). Nothing was deleted. Restart Windows, which ends it, then run -Remove again." }
        }
    }
    $failed = $false
    foreach ($m in $r.Mine) {
        # The machine goes first and what closes this PC to it last, so nothing goes after something that didn't. The
        # settings, by which the next run knows the rest, are at the end.
        if ($failed) { Say "not deleted, because of the above: $($m.Text)"; continue }
        try { Remove-One $m $s; Say "deleted: $($m.Text)" } catch { $failed = $true; Say "NOT deleted: $($m.Text): $($_.Exception.Message)" }
    }
    if ($s.Mode -eq 'subscription') { $second = "At Anthropic, revoke the Claude token that the machine had, which 'claude setup-token' printed. Make a new one for the next." }
    else { $second = 'At Anthropic, delete the API key that the machine had, and make a new one for the next.' }
    Write-Host @"

The disk was deleted, not overwritten: what was on it, these two too, can stay on this PC's drive. Only this ends their use:
  1. In Cuttle, revoke this runner's token:  cuttle runner-token revoke
  2. $second
"@
    if ($failed) { Stop-Here 'Something is left. Run -Remove again.' }
    if ($r.InUse) { Stop-Here "The virtual switch $NetName is left, because another machine uses it. Take that machine off it, then run -Remove again." }
    if ($r.Changed) { Stop-Here "The virtual switch $NetName is left, because somebody has changed it since -Install. Make it Internal again or delete it, both in Hyper-V Manager, then run -Remove again." }
}

# --- main ---

# A test loads the functions with a dot in front, and runs nothing.
if ($MyInvocation.InvocationName -eq '.') { return }

$script:Changed = $false
$script:Handed = ''
$script:Guest = ''
$script:Lock = $null
$script:Faults = @()
$script:Logged = $false
try {
    if (@($Install, $Verify, $Start, $Watch, $Update, $Remove | Where-Object { $_ }).Count -ne 1) {
        Write-Host 'usage: .\cuttle-hyperv.ps1 -Install ... | -Verify | -Start | -Update ... | -Remove     (the first lines of this script say more)'
        exit 2
    }
    if ($Install) { Invoke-Install } elseif ($Verify) { Invoke-Verify } elseif ($Start) { Invoke-Start } elseif ($Watch) { Invoke-Watch } elseif ($Update) { Invoke-Update } else { Invoke-Remove }
    exit 0
} catch {
    Write-Host "`ncuttle: $($_.Exception.Message)"
    if ($Install) { foreach ($l in Get-WayOut) { Say $l } }
    exit 1
} finally { Exit-Lock }
