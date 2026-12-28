# Tests of cuttle-hyperv.ps1 without Hyper-V, in Windows PowerShell 5.1: its reckoning, and -Verify against
# a PC of made-up answers (taken from a real one), with each setting broken alone. It writes files of its own in the
# temp folder and, only in CI, makes two tasks of its own; both go again. It does not run on a PC where a machine of Cuttle is.
. (Join-Path $PSScriptRoot 'cuttle-hyperv.ps1')
if ((Test-Installed) -or (Get-SourceLog)) { [Console]::WriteLine('A machine of Cuttle is on this PC, or something is left of one. These tests do not run beside it.'); exit 1 }
$script:Failed = 0
# Not Write-Host, for which there is a stand-in below.
function Tell([string]$text) { [Console]::WriteLine($text) }
function Same([string]$what, $got, $want) {
    if ("$($got -join '|')" -cne "$($want -join '|')") { $script:Failed++; Tell "FAIL $what`n  got:  $($got -join '|')`n  want: $($want -join '|')" }
}
function Refuses([string]$what, [string]$says, [scriptblock]$do) {
    try { [void](& $do); $script:Failed++; Tell "FAIL ${what}: it goes on" }
    catch { if ("$_" -notlike "*$says*") { $script:Failed++; Tell "FAIL ${what}: $_" } }
}

# --- addresses ---
foreach ($a in '192.0.2.7', '10.0.0.1', '223.255.255.255') { Same "address $a" (Test-Address $a) $true }
foreach ($a in '', '1.2.3', '1.2.3.256', '01.2.3.4', '0.1.2.3', '127.0.0.1', '224.0.0.1', '1.2.3.4 ', "1.2.3.$([char]0x0663)", "1.2.3.4`n", 'a.b.c.d', '::1') { Same "address `"$a`"" (Test-Address $a) $false }
Same 'overlap' (Test-Overlap '172.31.254.0/29' '172.31.0.0/16') $true
Same 'overlap, the other way' (Test-Overlap '172.31.0.0/16' '172.31.254.0/29') $true
Same 'next to it' (Test-Overlap '172.31.254.0/29' '172.31.254.8/29') $false
Same 'one address' (Test-Overlap '172.31.254.7/32' '172.31.254.0/29') $true
Same 'covered' (Get-Uncovered @('10.1.2.0/24', '172.32.0.0/16', '172.31.0.0/20', '203.0.113.5/32', '192.0.0.0/8') $AlwaysDenied) @('172.32.0.0/16', '203.0.113.5/32', '192.0.0.0/8')
foreach ($u in @('https://cuttle.example.com:8443', 'cuttle.example.com 8443'), @('https://c', 'c 443'), @('https://192.0.2.7:1', '192.0.2.7 1')) { $r = Read-Server $u[0]; Same $u[0] "$($r.Name) $($r.Port)" $u[1] }
foreach ($u in '', 'http://a:1', 'https://', 'https://a:0', 'https://a:65536', 'https://a:1/x', 'https://a b', 'https://a;b', 'https://a..b', 'https://localhost:1', "https://a:1`n", 'https://-a') { Refuses "server `"$u`"" '-Server must be' { Read-Server $u } }

# --- the list of checksums, the blanks ---
$x = 'a' * 64; $y = 'b' * 64
Same 'the sum of a file' (Find-Sum "$x  one`r`n$y  two`n" 'two') $y
Refuses 'a file that is not on the list' 'no line for' { Find-Sum "$x  one`n" 'on' }
Refuses 'another case' 'no line for' { Find-Sum "$x  one`n" 'One' }
Same 'blanks' (Set-Blanks "a @HOST@`r`nb @HOST@ @GUEST@ x@y" @{ HOST = '1'; GUEST = '2' }) "a 1`nb 1 2 x@y"
Refuses 'a blank left' '@OTHER@' { Set-Blanks 'a @OTHER@' @{ HOST = '1' } }
[void](Set-Blanks ([IO.File]::ReadAllText((Join-Path $PSScriptRoot 'autoinstall.yaml'))) @{ GUEST = '2'; HOST = '1'; RESOLVER = '3'; PUBKEY = 'k' })
Same 'plain text' (ConvertTo-Plain "a$([char]27)[31mb`r`nc$([char]7)") "a[31mb`nc"

# --- keys ---
$t = Join-Path ([IO.Path]::GetTempPath()) "cuttle-test-$([guid]::NewGuid())"
try {
    foreach ($c in @('sk-ant-1234567890', ''), @("sk-ant-1234567890`r`n", ''), @("$([char]0xfeff)sk-ant-1234567890", 'no key'), @('short', 'no key'), @('two words here', 'no key')) {
        [IO.File]::WriteAllText($t, $c[0], (New-Object Text.UTF8Encoding $false))
        if ($c[1]) { Refuses "key `"$($c[0])`"" $c[1] { Assert-Secret 'KeyFile' $t } } else { Assert-Secret 'KeyFile' $t }
    }
    [IO.File]::WriteAllText($t, 'sk-ant-1234567890', [Text.Encoding]::Unicode)
    Refuses 'a key in UTF-16' 'no key' { Assert-Secret 'KeyFile' $t }
} finally { [IO.File]::Delete($t) }

# --- access lists, as a real PC had them after the machine was made ---
$id = '9002cedb-5024-4fa5-a406-1f9f9f4c3fc3'; $vm = 'S-1-5-83-1-2416103131-1336234020-2669610660-3275705503'
Same "the machine's account" (Get-VmSid $id) $vm
$cap = $SidHyperV; $person = 'S-1-5-21-1-2-3-1001'
$diskList = "O:BAD:AI(A;;0x12019f;;;$vm)(A;;0x12019f;;;$cap)(A;ID;FA;;;BA)(A;ID;FA;;;$cap)(A;ID;FA;;;SY)"
$folder = "O:BAD:PAI(A;OICIIO;GA;;;CO)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x12008f;;;S-1-5-83-0)(A;CIIO;DCLCGR;;;S-1-5-83-0)(A;OICIIO;GA;;;$cap)(A;;FA;;;$cap)"
foreach ($c in @('the disk', $diskList, 'disk', $false), @('the folder', $folder, 'folder', $true), @('a new folder', $PrivateFolder, 'root', $true), @('the key', $PrivateFile, 'key', $true)) {
    Same $c[0] (Get-AclFaults $c[1] (Get-Allowed $c[2] $id) $c[3]) @()
    foreach ($more in "(A;;FR;;;$person)", '(A;;FR;;;BU)', '(A;;FR;;;WD)', '(D;;FA;;;BU)') { Same "$($c[0]) with $more" @(Get-AclFaults ($c[1] + $more) (Get-Allowed $c[2] $id) $c[3]).Count 1 }
    Same "$($c[0]), another owner" (Get-AclFaults ($c[1] -replace '^O:BA', "O:$person") (Get-Allowed $c[2] $id) $c[3]) @("it belongs to $person")
}
Same 'a folder that inherits' (Get-AclFaults ($PrivateFolder -replace 'D:P', 'D:') (Get-Allowed 'root' '') $true) @('it takes over the rights of the folder above')
Same 'no list at all' (Get-AclFaults 'O:BAD:NO_ACCESS_CONTROL' (Get-Allowed 'file' '') $false) @('everybody may do everything')
Same "Hyper-V's entry on a file" @(Get-AclFaults "$PrivateFile(A;;FA;;;$cap)" (Get-Allowed 'file' $id) $true).Count 1
Same "Hyper-V's entry on the key" @(Get-AclFaults "$PrivateFile(A;;FR;;;$cap)" (Get-Allowed 'key' $id) $true).Count 1
Same "another machine's disk" @(Get-AclFaults $diskList (Get-Allowed 'disk' '00000000-0000-0000-0000-000000000001') $false).Count 1
Same 'the machines may do more in the folder' @(Get-AclFaults "$folder(A;;FA;;;S-1-5-83-0)" (Get-Allowed 'folder' '') $true).Count 1

Same 'a refusal for an account that belongs there' @(Get-AclFaults "$PrivateFolder(D;;FA;;;SY)" (Get-Allowed 'root' '') $true).Count 1
# The same with real folders and files, for which this must run as administrator.
$t = Join-Path ([IO.Path]::GetTempPath()) "cuttle-test-$([guid]::NewGuid())"
try {
    New-PrivateFolder $t
    foreach ($w in 'root', 'folder') { Same "a real $w" @(Get-FileFaults $t $w '') @() }
    [void][IO.Directory]::CreateDirectory("$t\in")
    foreach ($w in 'root', 'folder') { Same "a real $w that inherits" @(Get-FileFaults "$t\in" $w '') @("$t\in: it takes over the rights of the folder above") }
    [IO.File]::WriteAllText("$t\f", 'x')
    foreach ($w in 'file', 'key') { Same "a real $w that inherits" @(Get-FileFaults "$t\f" $w '') @("$t\f: it takes over the rights of the folder above") }
    Refuses 'a private file over one that inherits' 'takes over the rights' { New-PrivateFile "$t\f" }
    New-PrivateFile "$t\p"; [IO.File]::WriteAllText("$t\p", 'x')
    Same 'a real private file' @(Get-FileFaults "$t\p" 'file' '') @()
    $keep = $SettingsFile; $SettingsFile = "$t\settings.json"
    try { foreach ($n in 1, 2) { Save-Settings ([pscustomobject]@{ A = $n }) }; Same 'the settings' "$(@(Get-FileFaults $SettingsFile 'file' '')) $(([IO.File]::ReadAllText($SettingsFile) | ConvertFrom-Json).A) $(Test-Path "$SettingsFile.new")" ' 2 False' } finally { $SettingsFile = $keep }
    Refuses 'a folder that is there already' 'is there already' { New-PrivateFolder "$t\in" }
    # The settings of an installation, written and read.
    & {
        $Root = "$t\root"; $Dir = "$Root\Hyper-V"; $SettingsFile = "$Root\settings.json"; [void]($Root, $Dir)
        Refuses 'settings without a folder' 'Cannot find path' { Read-Settings }
        New-PrivateFolder $Root; New-PrivateFolder $Dir
        Refuses 'no settings' 'is missing, so what belongs to Cuttle here is unknown' { Read-Settings }
        # As the first version had them.
        New-PrivateFile "$Dir\settings.json"; [IO.File]::WriteAllText("$Dir\settings.json", '{"Version":1,"VmId":"x"}')
        Refuses 'an earlier version' 'made by another version of this script' { Read-Settings }
        Refuses 'an earlier version, installed over' 'made by another version of this script' { Assert-Fresh }
        [IO.File]::Delete("$Dir\settings.json")
        $good = [pscustomobject]@{ Version = $SettingsVersion; Server = 'https://c.test:8443'; CuttleAddress = '10.0.0.7'; Port = 8443; Resolver = '1.1.1.1'; Mode = 'api-key'; OwnCa = $false; Prefix = '172.31.254.0/29'; HostAddress = '172.31.254.1'
            GuestAddress = '172.31.254.2'; Denied = @($AlwaysDenied) + '203.0.113.9/32'; SwitchId = ''; AdapterId = ''; VmId = ''; MadeRoot = $true; MadeSource = $false; Ready = $false }
        Save-Settings $good; Same 'settings of an installation that was cut off' (Read-Settings).Prefix '172.31.254.0/29'
        Refuses 'installed over' 'from an earlier -Install' { Assert-Fresh }
        foreach ($n in 'SwitchId', 'AdapterId', 'VmId') { $good.$n = $id }
        Save-Settings $good; $back = Read-Settings; Same 'settings, read back' "$($back.VmId) $($back.Port) $($back.Ready) $($back.Denied.Count)" "$id 8443 False $($AlwaysDenied.Count + 1)"
        foreach ($c in @(
                @('Server', 'http://c.test'), @('Server', 'https://c.test:8443 x'), @('Server', 5), @('Port', 443), @('Port', '8443'), @('CuttleAddress', '10.0.0.7 -x'), @('CuttleAddress', ''), @('Resolver', 'dns'), @('Mode', 'api-key; id'), @('Mode', ''),
                @('OwnCa', 'yes'), @('MadeRoot', 1), @('MadeSource', $null), @('Ready', 'false'), @('Prefix', '10.0.0.0/29'), @('HostAddress', '172.31.254.3'), @('HostAddress', @()), @('GuestAddress', '-oProxyCommand=x'), @('GuestAddress', '172.31.254.1'),
                @('Denied', @($AlwaysDenied[1..6])), @('Denied', @(@($AlwaysDenied) + '0.0.0.0/0')), @('Denied', @(@($AlwaysDenied) + '1.2.3.400/32')), @('Denied', @(@($AlwaysDenied) + 'x')), @('Denied', @(@($AlwaysDenied) + '')), @('Denied', @(@($AlwaysDenied) + 0)), @('Denied', @(@($AlwaysDenied) + $false)), @('Denied', $null),
                @('VmId', 'x'), @('VmId', "$id`n"), @('SwitchId', '*'), @('AdapterId', 7)
            )) {
            $bad = $good.PSObject.Copy(); $bad.($c[0]) = $c[1]; Save-Settings $bad
            Refuses "a value that is wrong: $($c[0]) $($c[1])" "isn't as -Install writes it: $($c[0])" { Read-Settings }
        }
        foreach ($n in @($good.PSObject.Properties | ForEach-Object { $_.Name })) {
            $bad = $good.PSObject.Copy(); $bad.PSObject.Properties.Remove($n); Save-Settings $bad
            Refuses "a value that is missing: $n" $(if ($n -eq 'Version') { "can't be read as settings of Cuttle" } else { "isn't as -Install writes it: $n" }) { Read-Settings }
        }
        $bad = $good.PSObject.Copy(); $bad.Version = 1; Save-Settings $bad
        Refuses 'another version' 'made by another version of this script' { Read-Settings }
        foreach ($x in '', '[]', '"x"', 'null') { Set-PrivateFile $SettingsFile $x; Refuses "settings that are $x" "can't be read as settings of Cuttle" { Read-Settings } }
        [IO.File]::Delete($SettingsFile); [IO.File]::WriteAllText($SettingsFile, (ConvertTo-Json $good))
        Refuses 'settings that take over the rights of the folder' "It isn't used" { Read-Settings }
        # Another run replaces them just now. Start-Sleep stands for the time in which it ends, and counts.
        & {
            $script:Slept = 0; $script:Then = {}
            function Start-Sleep { $script:Slept++; & $script:Then; [Threading.Thread]::Sleep(50) }
            Refuses 'a wrong list, at once' "It isn't used" { Read-Settings }; Same 'a wrong list is looked at once' $script:Slept 0
            [IO.File]::Delete($SettingsFile); Set-PrivateFile $SettingsFile '{"Version":1}'; Refuses 'another version, at once' 'made by another version' { Read-Settings }; Same 'another version is read once' $script:Slept 0
            Set-PrivateFile $SettingsFile 'x'; Refuses 'no JSON, at once' 'JSON' { Read-Settings }; Same 'no JSON is read once' $script:Slept 0
            Save-Settings $good; [IO.File]::Move($SettingsFile, "$SettingsFile.away")
            $script:Then = { if ($script:Slept -eq 2) { [IO.File]::Move("$SettingsFile.away", $SettingsFile) } }
            Same 'gone, then there' "$((Read-Settings).VmId) $script:Slept" "$id 2"
            foreach ($what in 'read', 'replaced') {
                $script:Slept = 0; $script:Held = [IO.File]::Open($SettingsFile, 'Open', 'Read', 'None'); $script:Then = { if ($script:Slept -eq 2) { $script:Held.Dispose() } }
                try { if ($what -eq 'read') { [void](Read-Settings) } else { Save-Settings $good } } finally { $script:Held.Dispose() }
                Same "in use, then ${what}" "$((Read-Settings).VmId) $script:Slept $(Test-Path "$SettingsFile.new")" "$id 2 False"
            }
            $script:Then = {}; $script:Held = [IO.File]::Open($SettingsFile, 'Open', 'Read', 'None')
            try { Refuses 'in use for good' 'being used by another process' { Read-Settings } } finally { $script:Held.Dispose() }
            [IO.File]::Delete($SettingsFile); $script:Slept = 0; $began = Get-Date
            Refuses 'gone for good' 'is missing, so what belongs to Cuttle here is unknown' { Read-Settings }
            Same 'gone for good: some seconds, not more' "$($script:Slept -gt 5) $(((Get-Date) - $began).TotalSeconds -lt 10)" 'True True'
        }
    }
    [void](New-Item -ItemType Junction -Path "$t\link" -Value "$t\in")
    Same 'a link' @(Get-FileFaults "$t\link" 'folder' '') @("$t\link is a link")
    # ssh-keygen gives its files to the person who runs it.
    $keep = $Dir; $Dir = "$t\in"
    try { Same 'the text of a new key' ((New-Key) -match '^ssh-ed25519 \S+ \S+\z') $true } finally { $Dir = $keep }
    Same 'a new key' @(Get-FileFaults "$t\in\key" 'key' '') @()
    Same 'its public half' @(Get-FileFaults "$t\in\key.pub" 'file' '') @()
    # What ssh writes, and the machine's host key.
    & {
        $Dir = "$t\ssh"; New-PrivateFolder $Dir; $script:Seen = @(); $script:Guest = '192.0.2.1'
        function Start-Process { param($FilePath, $ArgumentList, $RedirectStandardOutput, $RedirectStandardError, $RedirectStandardInput, [switch]$NoNewWindow, [switch]$PassThru)
            foreach ($f in $RedirectStandardOutput, $RedirectStandardError, "$Dir\known_hosts.try") { $script:Seen += "$([IO.Path]::GetFileName($f)):$(@(Get-FileFaults $f 'file' ''))" }; throw 'far enough' }
        function Get-VM { param($Name) [pscustomobject]@{ State = 'Running' } }
        Refuses 'ssh, as far as its files' 'far enough' { Wait-FirstSignIn 1 }
        Same 'the files of ssh' $script:Seen @('out.txt:', 'err.txt:', 'known_hosts.try:')
    }
    # The disk with the installer's answers, read back.
    $files = @{ 'user-data' = "a`n"; 'meta-data' = 'b' }
    foreach ($c in @(
            @('as written', { }, @()), @("Windows's own folder", { [void][IO.Directory]::CreateDirectory("$seedDir\System Volume Information") }, @()),
            @('another file', { [IO.File]::WriteAllText("$seedDir\vendor-data", 'x') }, @('a file vendor-data')), @('another folder', { [void][IO.Directory]::CreateDirectory("$seedDir\x") }, @('a folder x')),
            @('other answers', { [IO.File]::WriteAllText("$seedDir\user-data", "A`n") }, @('user-data is another')), @('a file gone', { [IO.File]::Delete("$seedDir\meta-data") }, @('meta-data is missing'))
        )) {
        $seedDir = "$t\$([guid]::NewGuid())"; [void][IO.Directory]::CreateDirectory($seedDir)
        foreach ($f in $files.Keys) { [IO.File]::WriteAllText("$seedDir\$f", $files[$f]) }
        & $c[1]; Same "the answers: $($c[0])" @(Get-SeedFaults $seedDir $files) $c[2]
    }
    # The same by New-Seed itself: somebody writes to the disk before it is read back.
    & {
        $script:SeedDir = "$t\mounted"; [void][IO.Directory]::CreateDirectory($script:SeedDir)
        $script:Letter = @('Z', 'Y', 'X', 'W', 'V' | Where-Object { -not (Test-Path "${_}:\") })[0]; $script:Calls = @()
        function New-VHD { }
        function Mount-VHD { param($Path, [switch]$ReadOnly, [switch]$Passthru) $script:Calls += "mount$(if ($ReadOnly) { ' to read' })"; if ($ReadOnly -and $script:Evil) { [IO.File]::WriteAllText("$script:SeedDir\vendor-data", 'x') }; 'disk' }
        function Dismount-VHD { param($Path) $script:Calls += 'dismount' }
        function Get-Disk { 'disk' }
        function Initialize-Disk { param($PartitionStyle) }
        function New-Partition { param([switch]$UseMaximumSize, [switch]$AssignDriveLetter) [pscustomobject]@{ DriveLetter = $script:Letter } }
        function Get-Partition { $script:Back | ForEach-Object { [pscustomobject]@{ DriveLetter = $_ } } }
        function Format-Volume { param($FileSystem, $NewFileSystemLabel, $Confirm) }
        subst "$($script:Letter):" $script:SeedDir
        try {
            $script:Evil = $false; $script:Back = @($script:Letter); New-Seed 'answers'
            Same 'the disk is read back when nobody can write' $script:Calls @('mount', 'dismount', 'mount to read', 'dismount')
            $script:Evil = $true; Refuses 'a disk that somebody else wrote to' 'a file vendor-data' { New-Seed 'answers' }
            # What can't be looked at is refused, and the disk is let go. Windows gives the character 0 for no letter.
            $script:Evil = $false
            foreach ($b in @('no letter', @([char]0)), @('two parts', @($script:Letter, $script:Letter)), @('no part', @())) {
                $script:Calls = @(); $script:Back = $b[1]
                Refuses "a disk with $($b[0])" "can't be read back" { New-Seed 'answers' }
                Same "the end of a disk with $($b[0])" $script:Calls @('mount', 'dismount', 'mount to read', 'dismount')
            }
        } finally { subst "$($script:Letter):" /D }
    }
    # The lock: held by another program, which then is killed. It leaves nothing.
    & {
        $LockFile = "$t\lock"; $script:Lock = $null
        Enter-Lock 0; Same 'the lock is a file' (Test-Path $LockFile) $true
        Exit-Lock; Exit-Lock; Same 'and gone with it' (Test-Path $LockFile) $false
        $p = Start-Process -FilePath $PowerShellExe -ArgumentList "-NoProfile -Command `". '$PSScriptRoot\cuttle-hyperv.ps1'; `$LockFile = '$LockFile'; Enter-Lock 0; Start-Sleep 60`"" -PassThru -WindowStyle Hidden
        try {
            $end = (Get-Date).AddSeconds(30); while (-not (Test-Path $LockFile) -and (Get-Date) -lt $end) { Start-Sleep -Milliseconds 100 }
            Refuses 'the lock of another run' 'Another run of this script is at work' { Enter-Lock 1 }
        } finally { $p.Kill(); $p.WaitForExit() }
        Enter-Lock 5; Exit-Lock
        Same 'after a run that was killed' (Test-Path $LockFile) $false
    }
    # Windows's own tasks. Only on a machine that is thrown away.
    if ($env:GITHUB_ACTIONS) {
        & {
            $TaskStart = 'Cuttle-Test-Start'; $TaskWatch = 'Cuttle-Test-Watch'; $Copy = "$t\not there.ps1"
            try { foreach ($n in $TaskStart, $TaskWatch) { New-Task $n; Same "the real task $n" (Read-Task $n) (Format-Task $n) } }
            finally { foreach ($n in $TaskStart, $TaskWatch) { Unregister-ScheduledTask -TaskName $n -TaskPath '\' -Confirm:$false } }
            Same 'a real task that is gone' (Read-Task $TaskWatch) "$TaskWatch is missing"
        }
    }
    # A PowerShell of its own, with the script as this one has it.
    $keep = $Copy; $Copy = "$t\cuttle-hyperv.ps1"
    try {
        Save-Copy
        Refuses 'a copy that is there already' 'is there already' { Save-Copy }
        Same 'the end of a fresh one' (Invoke-Fresh 'exit 7') 7
        Same 'it has the functions' (Invoke-Fresh "if (Test-Address '192.0.2.7') { exit 5 }") 5
        Same 'its fault' (Invoke-Fresh "Stop-Here 'this line belongs to the test'; exit 0") 100
        Same 'a command that fails in it' (Invoke-Fresh "Get-Item 'C:\no such file'; exit 0") 100
        Same 'the copy' ([IO.File]::ReadAllText($Copy) -ceq [IO.File]::ReadAllText((Join-Path $PSScriptRoot 'cuttle-hyperv.ps1'))) $true
        Same "the copy's list" @(Get-FileFaults $Copy 'file' '') @()
        [IO.File]::AppendAllText($Copy, "`n# more")
        Refuses 'a copy that somebody changed' "isn't this script" { Invoke-Fresh 'exit 7' }
        Update-Copy; Same 'the copy, brought up to date' "$([IO.File]::ReadAllText($Copy) -ceq $Text) $(@(Get-FileFaults $Copy 'file' '')) $(Test-Path "$Copy.new")" 'True  False'
        [IO.File]::Delete($Copy); [IO.File]::WriteAllText($Copy, $Text, [Text.Encoding]::ASCII)
        Refuses "a copy that takes over the folder's rights" "It isn't run" { Invoke-Fresh 'exit 7' }
    } finally { $Copy = $keep }
} finally { if (Test-Path "$t\link") { [IO.Directory]::Delete("$t\link") }; if (Test-Path $t) { [IO.Directory]::Delete($t, $true) } }

# --- the end of an installation whose runner doesn't run ---
foreach ($l in "cuttle runner: token file /home/cuttle/.config/cuttle/runner-token holds no runner token (cuttle_rt_)`nactivating", "Cuttle doesn't take this runner's token, which was revoked`nfailed") { Same 'a wrong token' ((Get-RunnerFault $l) -like '*only its token is wrong*-Remove, then -Install*') $true }
Same 'another fault of the runner' ((Get-RunnerFault "no key`nfailed") -like '*token*') $false

# --- another firewall: by Windows's list of those that took a part over, and by those that say they are on ---
# Windows Server, which CI has, keeps no such list.
if ((Get-CimInstance Win32_OperatingSystem).ProductType -eq 1) { Same 'other firewalls, as this machine has them' @(Get-OtherFirewalls) @() }
Same 'other firewalls' (& {
        function New-Object { param($ComObject) [pscustomobject]@{ DisplayName = 'boot only'; RuleCategories = @(0) }; [pscustomobject]@{ DisplayName = 'took over'; RuleCategories = @(0, 2) } }
        function Get-CimInstance { [pscustomobject]@{ displayName = 'is on'; productState = 0x41000 }; [pscustomobject]@{ displayName = 'is off'; productState = 0x40000 } }
        Get-OtherFirewalls
    }) @('took over', 'is on')

# --- NetBIOS: Windows says 84 while a new adapter has no address ---
& {
    function Get-CimInstance { 'its settings' }
    function Start-Sleep { }
    function Invoke-CimMethod { param($InputObject, $MethodName, $Arguments) $script:Asked++; [pscustomobject]@{ ReturnValue = $(if ($script:Asked -gt $script:Until) { 0 } else { 84 }) } }
    $script:Asked = 0; $script:Until = 3; Disable-NetBios 5
    Same 'NetBIOS, asked until Windows does it' $script:Asked 4
    $script:Until = 1000000000
    Refuses 'NetBIOS, which stays on' 'it answers 84' { Disable-NetBios 5 1 }
}

# --- -Verify: a PC of made-up answers ---
function Obj([hashtable]$h) { return [pscustomobject]$h }
$S = Obj @{ Server = 'https://c.test:8443'; CuttleAddress = '10.0.0.7'; Port = 8443; Resolver = '1.1.1.1'; Mode = 'api-key'; OwnCa = $false; Prefix = '172.31.254.0/29'
    HostAddress = '172.31.254.1'; GuestAddress = '172.31.254.2'; Denied = @($AlwaysDenied) + '203.0.113.0/24'; SwitchId = 'sw'; AdapterId = '37dced81-5401-46d8-881e-c7606df37e87'; VmId = $id; MadeRoot = $true; MadeSource = $true; Ready = $true }
$alias = 'vEthernet (CuttleNAT)'
# One of the two tasks, as Windows gives it.
function Task($name) {
    $boot = $name -eq $TaskStart
    return Obj @{ TaskName = $name; State = 'Ready'; Actions = @(Obj @{ Execute = $PowerShellExe; Arguments = (Get-TaskArguments $name) }); Principal = Obj @{ UserId = 'SYSTEM'; RunLevel = 'Highest' }
        Triggers = @(Obj @{ CimClass = Obj @{ CimClassName = $(if ($boot) { 'MSFT_TaskBootTrigger' } else { 'MSFT_TaskTimeTrigger' }) }; Enabled = $true; EndBoundary = $null; StartBoundary = '2020-01-01T00:00:00'
                Repetition = Obj @{ Interval = $(if ($boot) { $null } else { 'PT10M' }); Duration = $null } })
        Settings = Obj @{ Enabled = $true; ExecutionTimeLimit = $(if ($boot) { 'PT30M' } else { 'PT15M' }); DisallowStartIfOnBatteries = $false; StopIfGoingOnBatteries = $false; RunOnlyIfIdle = $false; RunOnlyIfNetworkAvailable = $false; StartWhenAvailable = $true; MultipleInstances = 'IgnoreNew' } }
}
function New-Pc {
    return @{
        Service = 'Running'; Scheduler = 'Running'; Tasks = @(Task $TaskStart; Task $TaskWatch); Products = @(); Center = @()
        Profiles = @('Domain', 'Private', 'Public' | ForEach-Object { Obj @{ Name = $_; Enabled = 'True'; AllowLocalFirewallRules = 'True'; DisabledInterfaceAliases = @() } })
        HostAdapter = @(Obj @{ SwitchName = 'CuttleNAT'; DeviceId = '{1}' }); Alias = $alias
        Fw = @(Get-FirewallRules $alias | ForEach-Object { Obj @{ Name = $_.Name; Direction = $_.Direction; Enabled = 'True'; Action = 'Block'; Profile = 'Any'; Protocol = $_.Protocol; LocalPort = $_.LocalPort; RemotePort = $_.RemotePort
                    LocalAddress = 'Any'; RemoteAddress = 'Any'; InterfaceAlias = @($_.Alias); Program = 'Any'; Service = 'Any' } })
        Bound = @($BindingsKept); Netbios = 2
        Addresses = @(Obj @{ IPAddress = '172.31.254.1'; PrefixLength = 29; ifIndex = 5 }); OtherAddresses = @('10.10.10.169', '127.0.0.1')
        Routes = @('0.0.0.0/0', '10.10.10.0/24', '172.31.254.0/29', '203.0.113.128/25', '224.0.0.0/4', '255.255.255.255/32', '127.0.0.0/8')
        SwitchType = 'Internal'; Nat = @(Obj @{ Name = 'CuttleNAT'; InternalIPInterfaceAddressPrefix = '172.31.254.0/29' }); Mappings = @()
        Vm = Obj @{ Name = 'cuttle'; State = 'Off'; Id = $id; Generation = 2; DynamicMemoryEnabled = $false; MemoryStartup = 6GB; ProcessorCount = 2; CheckpointType = 'Disabled'; AutomaticCheckpointsEnabled = $false
            AutomaticStartAction = 'Nothing'; AutomaticStopAction = 'ShutDown'; EnhancedSessionTransportType = 'VMBus'; OperationalStatus = 'Ok'; SecondaryOperationalStatus = $null }
        Snapshots = @(); Firmware = Obj @{ SecureBoot = 'On'; SecureBootTemplate = 'MicrosoftUEFICertificateAuthority' }; Nested = $false
        Services = @($ServicesOff | ForEach-Object { Obj @{ Id = "Microsoft:X\$_"; Enabled = $false } }) + @($ServicesOn | ForEach-Object { Obj @{ Id = "Microsoft:X\$_"; Enabled = $true } })
        Adapters = @(Obj @{ VMName = 'cuttle'; VMId = $id; SwitchName = 'CuttleNAT'; SwitchId = 'sw'; MacAddressSpoofing = 'Off'; DhcpGuard = 'On'; RouterGuard = 'On'; PortMirroringMode = 'None' }); OtherAdapters = @()
        OtherVms = @(); OtherSwitches = @(); OtherDisks = @(); Fails = ''
        Acl = @(Get-Rules $S); PlainAcl = @(); Disks = @($Disk); Dvd = @(); Com = @('', ''); Gpu = @(); Dda = @(); Files = @(); CopyFaults = @(); RootFaults = @(); SettingsFaults = @(); Log = 'Application'; InDir = @(); Gone = @(); Closed = @()
    }
}
# These stand in for Windows's own: a function goes before a cmdlet of the same name.
function Get-Service { param($Name) Obj @{ Status = $(if ($Name -eq 'Schedule') { $Pc.Scheduler } else { $Pc.Service }) } }
function Get-ScheduledTask { param($TaskName, $TaskPath, $ErrorAction) if ($TaskPath -ne '\') { throw 'any folder' }; $Pc.Tasks | Where-Object { -not $TaskName -or $_.TaskName -eq $TaskName } }
function Get-OtherFirewalls { $Pc.Products }
function Get-NetFirewallProfile { param($PolicyStore) if ($PolicyStore -ne 'ActiveStore') { throw 'another store' }; $Pc.Profiles }
function Get-VMNetworkAdapter { param([switch]$ManagementOS, $VMName) if ($ManagementOS) { $Pc.HostAdapter } elseif ($VMName -eq '*') { $Pc.Adapters + $Pc.OtherAdapters } else { $Pc.Adapters } }
function Get-NetAdapter { param([switch]$IncludeHidden) Obj @{ Name = $Pc.Alias; DeviceID = '{1}'; ifIndex = 5 }; Obj @{ Name = 'Ethernet'; DeviceID = '{2}'; ifIndex = 12 } }
function Get-NetFirewallRule { param($Name, $ErrorAction) $Pc.Fw | Where-Object { $_.Name -in $Name } }
function Same-Rule { process { $_ } }
foreach ($f in 'Port', 'Address', 'Interface', 'Application', 'Service') { Set-Alias "Get-NetFirewall${f}Filter" Same-Rule }
function Get-NetAdapterBinding { param($Name, $ComponentID, [switch]$AllBindings)
    if ($ComponentID) { return Obj @{ ComponentID = $ComponentID; Enabled = ($ComponentID -in $Pc.Bound) } }
    if (-not $AllBindings) { throw 'not all of them' }
    $Pc.Bound | ForEach-Object { Obj @{ ComponentID = $_; Enabled = $true } }; Obj @{ ComponentID = 'ms_server'; Enabled = $false } }
function Get-CimInstance { param($ClassName, $Filter) if ($Filter -ne 'InterfaceIndex=5') { throw 'another adapter' }; Obj @{ TcpipNetbiosOptions = $Pc.Netbios } }
function Get-NetIPAddress { param($AddressFamily, $InterfaceIndex) $Pc.Addresses; if (-not $InterfaceIndex) { $Pc.OtherAddresses | ForEach-Object { Obj @{ IPAddress = $_; PrefixLength = 24 } } } }
function Get-NetRoute { param($AddressFamily) $Pc.Routes | ForEach-Object { Obj @{ DestinationPrefix = $_ } } }
function Get-VMSwitch { param($Name) if ($Pc.SwitchType) { Obj @{ Name = 'CuttleNAT'; SwitchType = $Pc.SwitchType; Id = 'sw' } }; $Pc.OtherSwitches }
function Get-NetNat { $Pc.Nat }
function Get-NetNatStaticMapping { $Pc.Mappings }
function Get-VM { param($Name) @($Pc.Vm) + $Pc.OtherVms | Where-Object { $_ } }
function Get-VMSnapshot { param($VMName) $Pc.Snapshots }
function Get-VMFirmware { param($VMName) $Pc.Firmware }
function Get-VMProcessor { param($VMName) Obj @{ ExposeVirtualizationExtensions = $Pc.Nested } }
function Get-VMIntegrationService { param($VMName) $Pc.Services }
function Get-VMNetworkAdapterExtendedAcl { param($VMName) $Pc.Acl }
function Get-VMNetworkAdapterAcl { param($VMName) $Pc.PlainAcl }
function Get-VMHardDiskDrive { param($VMName, $VM) $(if (-not $VM) { $Pc.Disks; $Pc.OtherDisks } elseif ($VM -eq $Pc.Vm) { $Pc.Disks } else { $Pc.OtherDisks }) | ForEach-Object { Obj @{ Path = $_ } } }
function Get-VMDvdDrive { param($VMName) $Pc.Dvd }
function Get-VMComPort { param($VMName) $Pc.Com | ForEach-Object { Obj @{ Path = $_ } } }
function Get-VMGpuPartitionAdapter { param($VMName) $Pc.Gpu }
function Get-VMAssignableDevice { param($VMName) $Pc.Dda }
function Get-FileFaults { param($path) if ((Split-Path -Leaf $path) -in $Pc.Gone + $Pc.Closed) { throw 'no such file' }; if ($path -eq $Dir) { $Pc.Files } elseif ($path -eq $Copy) { $Pc.CopyFaults } elseif ($path -eq $Root) { $Pc.RootFaults } elseif ($path -eq $SettingsFile) { $Pc.SettingsFaults } }
function Get-SourceLog { $Pc.Log }
function Get-ChildItem { $Pc.InDir | ForEach-Object { Obj @{ Name = $_; FullName = "$Dir\$_" } } }
# From here on nothing reaches Windows: each command of the script that may change something throws, unless a test has a
# stand-in for it. So does what writes the script's files. Such a call also counts by itself, since the script may catch it.
$script:Reached = @()
& {
    $ast = [Management.Automation.Language.Parser]::ParseFile((Join-Path $PSScriptRoot 'cuttle-hyperv.ps1'), [ref]$null, [ref]$null)
    $own = @($ast.FindAll({ $args[0] -is [Management.Automation.Language.FunctionDefinitionAst] }, $true) | ForEach-Object { $_.Name })
    $used = @($ast.FindAll({ $args[0] -is [Management.Automation.Language.CommandAst] }, $true) | ForEach-Object { $_.GetCommandName() } | Where-Object { $_ -like '*-*' -and $_ -notin $own } | Sort-Object -Unique)
    $harmless = 'New-Object', 'New-TimeSpan', 'New-ScheduledTaskAction', 'New-ScheduledTaskPrincipal', 'New-ScheduledTaskSettingsSet', 'New-ScheduledTaskTrigger', 'Set-StrictMode', 'Start-Sleep', 'Write-Host', 'Write-Warning'
    $script:Guarded = @($used | Where-Object { $_ -notin $harmless -and $_ -notmatch '^(Get|Test|Read|Select|Where|ForEach|Sort|Split|Join|ConvertTo|ConvertFrom)-' }) + 'New-PrivateFile', 'New-PrivateFolder', 'Enter-Lock'
}
foreach ($f in $script:Guarded) { . ([scriptblock]::Create("function $f { `$script:Reached += '$f'; throw 'the test has no stand-in for $f' }")) }
foreach ($f in 'Remove-EventLog', 'Register-ScheduledTask', 'Stop-VM', 'New-PrivateFile') { Refuses "$f without a stand-in" "no stand-in for $f" ([scriptblock]::Create("$f 'x' -ErrorAction SilentlyContinue")) }
Same 'and it counts' $script:Reached @('Remove-EventLog', 'Register-ScheduledTask', 'Stop-VM', 'New-PrivateFile'); $script:Reached = @()

$script:Said = @()
function Write-Host { param($Object) $script:Said += "$Object" }
function Wrong { $script:Said = @(); $n = Test-All $S; return @($n) + @($script:Said | Where-Object { $_ -like '  WRONG*' } | ForEach-Object { $_.Substring(9) }) }

$Pc = New-Pc
$good = Wrong
if ("$good" -ne '0') { Tell ($script:Said -join "`n") }
Same 'a PC as it must be' $good @(0)
# A file of ssh that goes between the list and the look at it is no fault. One that is there and can't be read is, and so is any other.
& {
    function Test-Path { param($LiteralPath) (Split-Path -Leaf $LiteralPath) -notin $Pc.Gone }
    foreach ($c in @('out.txt', 'Gone', 0), @('err.txt', 'Gone', 0), @('out.txt', 'Closed', 1), @('key', 'Gone', 1), @('cuttle.vhdx', 'Gone', 1)) {
        $Pc = New-Pc; $Pc.InDir = @('known_hosts', $c[0]); $Pc.($c[1]) = @($c[0])
        Same "a file in the folder: $($c[0]) $($c[1])" (Wrong) $(if ($c[2]) { @(1, 'who may open its files') } else { @(0) })
    }
    # The others are looked at all the same.
    $Pc = New-Pc; $Pc.InDir = @('out.txt', 'key'); $Pc.Gone = @('out.txt'); $Pc.Closed = @('key'); Same 'a file after one that is gone' (Wrong) @(1, 'who may open its files')
}
$Pc = New-Pc
$names = @(Get-Checks $S | ForEach-Object { $_.Name })
$seen = @{}
$rule = 'the rules on its adapter'
foreach ($c in @(
        @('Windows Firewall', { $Pc.Profiles[2].Enabled = 'False' }), @('Windows Firewall', { $Pc.Profiles[0].AllowLocalFirewallRules = 'False' }), @('Windows Firewall', { $Pc.Profiles[1].DisabledInterfaceAliases = @($alias) }),
        @('Windows Firewall', { $Pc.Service = 'Stopped' }), @('Windows Firewall', { $Pc.Products = @('Other') }),
        @('firewall rule CuttleNAT-all-in', { $Pc.Fw[0].Enabled = 'False' }), @('firewall rule CuttleNAT-all-in', { $Pc.Fw[0].RemoteAddress = '172.31.254.2' }), @('firewall rule CuttleNAT-all-in', { $Pc.Fw[0].Action = 'Allow' }),
        @('firewall rule CuttleNAT-all-in', { $Pc.Fw[0].Program = 'x' }), @('firewall rule CuttleNAT-all-in', { $Pc.Fw[0].Profile = 'Public' }), @('firewall rule CuttleNAT-names-in', { $Pc.Fw[1].LocalPort = @('5355', '5353') }),
        @('firewall rule CuttleNAT-names-out', { $Pc.Fw[2].InterfaceAlias = @('Ethernet') }), @('firewall rule CuttleNAT-ssdp-out', { $Pc.Fw = $Pc.Fw[0..2] }),
        @("this PC's adapter", { $Pc.Alias = 'renamed' }),
        @('bound to that adapter, beside IPv4', { $Pc.Bound += 'ms_ndisuio' }), @('bound to that adapter, beside IPv4', { $Pc.Bound += 'ms_tcpip6' }), @('bound to that adapter, beside IPv4', { $Pc.Bound = @($Pc.Bound -ne 'ms_tcpip') }),
        @('NetBIOS on that adapter', { $Pc.Netbios = 0 }), @("this PC's address there", { $Pc.Addresses += Obj @{ IPAddress = '172.31.254.3'; PrefixLength = 29; ifIndex = 5 } }),
        @('the switch', { $Pc.SwitchType = 'External' }), @('the NAT', { $Pc.Nat = @() }), @('ways in through the NAT', { $Pc.Mappings = @(Obj @{ NatName = 'CuttleNAT'; Protocol = 'TCP'; ExternalPort = 1; InternalIPAddress = 'x'; InternalPort = 2 }) }),
        @('other machines on that switch', { $Pc.OtherAdapters = @(Obj @{ VMName = 'other'; SwitchName = 'CuttleNAT' }) }),
        @('the virtual machine', { $Pc.Vm.Id = [guid]::NewGuid() }), @('its kind and size', { $Pc.Vm.DynamicMemoryEnabled = $true }), @('its kind and size', { $Pc.Vm.MemoryStartup = 4GB }), @('its kind and size', { $Pc.Vm.Generation = 1 }),
        @('checkpoints', { $Pc.Vm.CheckpointType = 'Standard' }), @('checkpoints', { $Pc.Vm.AutomaticCheckpointsEnabled = $true }), @('checkpoints', { $Pc.Snapshots = @(1) }),
        @('when Windows starts and stops', { $Pc.Vm.AutomaticStartAction = 'Start' }), @('when Windows starts and stops', { $Pc.Vm.AutomaticStopAction = 'Save' }), @('the enhanced session', { $Pc.Vm.EnhancedSessionTransportType = 'HvSocket' }),
        @('Secure Boot', { $Pc.Firmware.SecureBoot = 'Off' }), @('Secure Boot', { $Pc.Firmware.SecureBootTemplate = 'MicrosoftWindows' }), @('nested virtualization', { $Pc.Nested = $true }),
        @('services between this PC and the machine', { $Pc.Services[0].Enabled = $true }), @('services between this PC and the machine', { $Pc.Services += Obj @{ Id = 'Microsoft:X\new'; Enabled = $true } }),
        @('its network adapter', { $Pc.Adapters[0].MacAddressSpoofing = 'On' }), @('its network adapter', { $Pc.Adapters[0].DhcpGuard = 'Off' }), @('its network adapter', { $Pc.Adapters[0].RouterGuard = 'Off' }),
        @('its network adapter', { $Pc.Adapters += Obj @{ VMName = 'cuttle'; SwitchName = 'Default Switch'; MacAddressSpoofing = 'Off'; DhcpGuard = 'On'; RouterGuard = 'On'; PortMirroringMode = 'None' } }),
        @($rule, { $Pc.Acl = @($Pc.Acl | Where-Object { $_.RemoteIPAddress -ne '::/0' }) }), @($rule, { $Pc.Acl += New-Rule 'Outbound' 'Allow' '0.0.0.0/0' 'ANY' 'ANY' 'ANY' $false 9999 }), @($rule, { $Pc.Acl[0].Weight = 2 }), @($rule, { $Pc.Acl = @() }),
        @($rule, { $Pc.Acl[0] | Add-Member LocalIPAddress '172.31.254.2' }), @('older rules on its adapter', { $Pc.PlainAcl = @(Obj @{ Action = 'Allow'; Direction = 'Both' }) }),
        @("networks of this PC that those rules don't close", { $Pc.Routes += '198.51.100.0/24' }), @("networks of this PC that those rules don't close", { $Pc.OtherAddresses += '198.51.100.9' }),
        @('its disks', { $Pc.Disks += 'C:\other.vhdx' }), @('its disks', { $Pc.Disks = @('C:\x.avhdx') }), @('its DVD drives', { $Pc.Dvd = @(Obj @{ Path = '' }) }), @('its serial ports', { $Pc.Com = @('\\.\pipe\x', '') }),
        @('devices of this PC in it', { $Pc.Gpu = @(1) }), @('devices of this PC in it', { $Pc.Dda = @(Obj @{ LocationPath = 'PCI' }) }), @('who may open its files', { $Pc.Files = @('x') }), @('who may open its files', { $Pc.CopyFaults = @('x') }),
        @('who may open its files', { $Pc.RootFaults = @('x') }), @('who may open its files', { $Pc.SettingsFaults = @('x') }), @("the event log of the source $EventSource", { $Pc.Log = $null }), @("the event log of the source $EventSource", { $Pc.Log = 'System' }),
        @($TaskWatch, { $Pc.Tasks[1].Settings.StartWhenAvailable = $false }), @($TaskWatch, { $Pc.Tasks[1].Settings.MultipleInstances = 'Parallel' }),
        @($TaskWatch, { $Pc.Tasks = @($Pc.Tasks[0]) }), @($TaskWatch, { $Pc.Tasks[1].State = 'Disabled' }), @($TaskWatch, { $Pc.Tasks[1].Settings.Enabled = $false }), @($TaskWatch, { $Pc.Tasks[1].Triggers[0].Enabled = $false }),
        @($TaskWatch, { $Pc.Tasks[1].Triggers[0].Repetition.Interval = 'P1D' }), @($TaskWatch, { $Pc.Tasks[1].Triggers[0].Repetition.Duration = 'P1D' }), @($TaskWatch, { $Pc.Tasks[1].Triggers[0].StartBoundary = '2999-01-01T00:00:00' }), @($TaskWatch, { $Pc.Tasks[1].Triggers[0].StartBoundary = '2025-01-01T00:00:00' }),
        @($TaskWatch, { $Pc.Tasks[1].Triggers[0].EndBoundary = '2999-01-01T00:00:00' }), @($TaskWatch, { $Pc.Tasks[1].Triggers += $Pc.Tasks[0].Triggers }), @($TaskWatch, { $Pc.Tasks[1].Actions[0].Arguments = $Pc.Tasks[0].Actions[0].Arguments }),
        @($TaskWatch, { $Pc.Tasks[1].Actions[0].Execute = 'powershell.exe' }), @($TaskWatch, { $Pc.Tasks[1].Actions += $Pc.Tasks[1].Actions[0] }), @($TaskWatch, { $Pc.Tasks[1].Principal.UserId = 'S-1-5-19' }), @($TaskWatch, { $Pc.Tasks[1].Principal.RunLevel = 'Limited' }),
        @($TaskWatch, { $Pc.Tasks[1].Settings.StopIfGoingOnBatteries = $true }), @($TaskWatch, { $Pc.Tasks[1].Settings.DisallowStartIfOnBatteries = $true }), @($TaskWatch, { $Pc.Tasks[1].Settings.RunOnlyIfIdle = $true }), @($TaskWatch, { $Pc.Tasks[1].Settings.ExecutionTimeLimit = 'PT1S' }),
        @($TaskStart, { $Pc.Tasks = @($Pc.Tasks[1]) }), @($TaskStart, { $Pc.Tasks[0].State = 'Disabled' }), @($TaskStart, { $Pc.Tasks[0].Triggers[0].CimClass.CimClassName = 'MSFT_TaskLogonTrigger' }),
        @($WholeInstall, { $S.Ready = $false })
    )) {
    $Pc = New-Pc; $kept = $S; $S = $S.PSObject.Copy(); & $c[1]
    $want = @(1) + $c[0]
    $seen[$c[0]] = 1
    Same "broken: $($c[0]) by$($c[1])" (Wrong) $want
    $S = $kept
}
Same 'settings that no test breaks' @($names | Where-Object { -not $seen[$_] }) @()
$Pc = New-Pc; $Pc.Scheduler = 'Stopped'
Same 'no Task Scheduler' (Wrong) @(2, $TaskStart, $TaskWatch)
$Pc = New-Pc
$keep = $S; $S = Obj @{ VmId = $id }
Same 'what must be cannot be told' (Wrong)[0] 1
$S = $keep
# When the watch last ran: words for a person, and never a fault.
& {
    function Get-ScheduledTaskInfo { param($TaskName, $TaskPath) if (-not $script:Last) { throw 'no such task' }; Obj @{ LastRunTime = $script:Last } }
    foreach ($c in @((Get-Date), '*last ran at*[0-9]'), @((Get-Date).AddMinutes(-21), '*more than 20 minutes ago*'), @([datetime]'1999-11-30', '*has not run yet'), @($null, "*can't be told: no such task")) { $script:Last = $c[0]; Same "the last look: $($c[0])" ((Get-LastLook) -like $c[1]) $true }
}
$Pc = New-Pc; $Pc.HostAdapter = @()
if ((Wrong)[0] -lt 2) { Same 'no adapter' 'it passes' 'it is refused' }
Same 'a rule in another order' (Format-Rules @($S | ForEach-Object { $r = @(Get-Rules $_); [array]::Reverse($r); $r })) (Format-Rules (Get-Rules $S))
# Word for word: direction, action, own address, other address, own port, other port, protocol, answers let in, weight.
Same 'the rules themselves' (Format-Rules (Get-Rules (Obj @{ Denied = @('10.0.0.0/8', '203.0.113.5/32'); Resolver = '1.1.1.1'; CuttleAddress = '10.0.0.7'; Port = 8443; HostAddress = '172.31.254.1' }))) ((@(
            'Inbound Deny ANY ANY ANY ANY ANY False 1', 'Outbound Deny ANY ANY ANY ANY ANY False 1', 'Inbound Deny ANY ::/0 ANY ANY ANY False 1000', 'Outbound Deny ANY ::/0 ANY ANY ANY False 1000',
            'Outbound Allow ANY 0.0.0.0/0 ANY 80 TCP True 100', 'Outbound Allow ANY 0.0.0.0/0 ANY 443 TCP True 101',
            'Inbound Deny ANY 10.0.0.0/8 ANY ANY ANY False 1001', 'Outbound Deny ANY 10.0.0.0/8 ANY ANY ANY False 1001', 'Inbound Deny ANY 203.0.113.5 ANY ANY ANY False 1002', 'Outbound Deny ANY 203.0.113.5 ANY ANY ANY False 1002',
            'Outbound Allow ANY 1.1.1.1 ANY 53 UDP True 9000', 'Outbound Allow ANY 1.1.1.1 ANY 53 TCP True 9001', 'Outbound Allow ANY 10.0.0.7 ANY 8443 TCP True 9002', 'Inbound Allow ANY 172.31.254.1 22 ANY TCP True 9003') | Sort-Object) -join "`n")
Same 'the disk itself while an export runs' (Format-Disk 'C:\x.vhdx' (Obj @{ OperationalStatus = 'Ok'; SecondaryOperationalStatus = 'ExportingVirtualMachine' })) 'C:\x.vhdx'
Same 'an export' (Format-Disk 'C:\x.avhdx' (Obj @{ OperationalStatus = 'Ok'; SecondaryOperationalStatus = 'ExportingVirtualMachine' })) 'C:\x.avhdx (an export of the machine is running: it copies the keys)'

# --- -Remove: what is Cuttle's, and what only looks like it ---
$script:Listed = @('cuttle.vhdx', 'key')
function Test-Path { param($LiteralPath, $PathType) $LiteralPath -eq $Dir }
function Get-ChildItem { $script:Listed | ForEach-Object { Obj @{ Name = $_; FullName = "$Dir\$_"; PSIsContainer = $false } } }
function Kinds($r) { return (@($r.Mine | ForEach-Object { $_.Kind }) -join ' ') + ' / ' + $r.Not.Count + $(if (@($r.Mine | Where-Object { $_.Kind -eq 'files' -and $_.Keep })) { ', the settings stay' }) }
$all = 'task vm task nat switch rule rule rule rule files / 0'
foreach ($c in @(
        @('all of it', { }, $all),
        @('without its tasks', { $Pc.Tasks = @() }, 'NONE vm nat switch rule rule rule rule files / 0'),
        @('cut off before the machine had a number', { $script:T.VmId = '' }, $all),
        @('another machine of that name', { $Pc.Vm.Id = [guid]::NewGuid(); $Pc.Adapters = @() }, 'nat switch rule rule rule rule files / 1'),
        @('the same, and ours never was', { $script:T.VmId = ''; $Pc.Disks = @('D:\theirs.vhdx'); $Pc.Adapters = @() }, 'nat switch rule rule rule rule files / 1'),
        @('a disk of somebody else in ours', { $Pc.Disks += 'D:\theirs.vhdx' }, 'vm nat switch rule rule rule rule files / 1'),
        @('a rule for another adapter', { $Pc.Fw[1].InterfaceAlias = @('Ethernet') }, 'vm nat switch rule rule rule files / 1'),
        @('cut off after the switch went', { $Pc.Vm = $null; $Pc.Nat = @(); $Pc.SwitchType = ''; foreach ($f in $Pc.Fw) { $f.InterfaceAlias = @('{37DCED81-5401-46D8-881E-C7606DF37E87}') } }, 'rule rule rule rule files / 0'),
        @('a rule for another adapter that is gone', { $Pc.Fw[1].InterfaceAlias = @('{00000000-5401-46D8-881E-C7606DF37E87}') }, 'vm nat switch rule rule rule files / 1'),
        @('a NAT for another network', { $Pc.Nat[0].InternalIPInterfaceAddressPrefix = '10.9.0.0/24' }, 'vm switch rule rule rule rule files / 1'),
        @('another switch of that name', { $script:T.SwitchId = 'other' }, 'vm nat rule rule rule rule files / 1'),
        @('our switch, which is a way out now', { $Pc.SwitchType = 'External' }, 'vm files / 1, the settings stay'),
        @('the same before the switch had a number', { $Pc.SwitchType = 'External'; $script:T.SwitchId = '' }, 'vm nat rule rule rule rule files / 1'),
        @('a switch that another machine uses', { $Pc.OtherAdapters = @(Obj @{ VMName = 'other'; VMId = 'o'; SwitchName = 'CuttleNAT'; SwitchId = 'sw' }) }, 'vm files / 1, the settings stay'),
        @('a second machine of that name', { $Pc.OtherVms = @(Obj @{ Name = 'cuttle'; State = 'Running'; Id = 'o' }); $Pc.OtherDisks = @('D:\theirs.vhdx') }, 'vm nat switch rule rule rule rule files / 1'),
        @('the same, on our switch', { $Pc.OtherVms = @(Obj @{ Name = 'cuttle'; State = 'Running'; Id = 'o' }); $Pc.OtherAdapters = @(Obj @{ VMName = 'cuttle'; VMId = 'o'; SwitchName = 'CuttleNAT'; SwitchId = 'sw' }) }, 'vm files / 2, the settings stay'),
        @('a second switch of that name, in use', { $Pc.OtherSwitches = @(Obj @{ Name = 'CuttleNAT'; SwitchType = 'Internal'; Id = 'sw2' }); $Pc.OtherAdapters = @(Obj @{ VMName = 'other'; VMId = 'o'; SwitchName = 'CuttleNAT'; SwitchId = 'sw2' }) }, 'vm nat switch rule rule rule rule files / 1'),
        @("a file in the old settings' place", { $script:Listed += 'settings.json' }, 'vm nat switch rule rule rule rule files / 1'),
        @("somebody's file", { $script:Listed += 'notes.txt' }, 'vm nat switch rule rule rule rule files / 1')
    )) {
    $Pc = New-Pc; $script:T = $S.PSObject.Copy(); $script:Listed = @('cuttle.vhdx', 'key')
    & $c[1]
    # The first task goes before the machine, and the one that watches it after.
    $want = $c[2]; if ($want -like 'NONE *') { $want = $want.Substring(5) } elseif ($want -ne $all) { $want = if ($want -like 'vm *') { $want -replace '^vm', 'task vm task' } else { "task task $want" } }
    Same "remove: $($c[0])" (Kinds (Get-Remains $script:T)) $want
}

# What it does then, with a second machine and a second switch of the same names. Every command here only notes what it was given.
& {
    function Assert-Admin { }
    function Read-Settings { $S }
    function Test-Path { param($LiteralPath, $PathType) $LiteralPath -eq $Dir }
    function Remove-Item { param($LiteralPath, [switch]$Recurse, [switch]$Force) $script:Did += "delete $LiteralPath" }
    function Did($what) { $script:Did += $what; if ($what -eq $Pc.Fails) { throw 'it does not go' } }
    function Named($kind, $name, $object) { if ($name) { "every $kind of the name" } else { "$kind $($object.Id)" } }
    # One that is asked to shut down is no turn-off, and fails here.
    function Stop-VM { param($Name, $VM, [switch]$TurnOff, [switch]$Force, $Confirm) if (-not $TurnOff) { throw 'asked' }; if ($script:Did -notcontains "stop $(Named 'machine' $Name $VM)") { Did "stop $(Named 'machine' $Name $VM)" } elseif ($Pc.Fails -like 'stop *') { throw 'it does not go' }; $VM.State = 'Off' }
    $script:Now = [datetime]'2030-01-01T12:00:00'
    function Get-Date { $script:Now }
    function Start-Sleep { param($Seconds) $script:Now = $script:Now.AddSeconds($Seconds) }
    function Remove-VM { param($Name, $VM, [switch]$Force) Did "remove $(Named 'machine' $Name $VM)"; $Pc.Vm = $null }
    function Remove-VMSwitch { param($Name, $VMSwitch, [switch]$Force) Did "remove $(Named 'switch' $Name $VMSwitch)"; $Pc.SwitchType = '' }
    function Remove-NetNat { param($Name, $Confirm) Did "remove nat $Name" }
    function Remove-NetFirewallRule { param($Name) Did "remove rule $Name" }
    function Remove-EventLog { param($Source, $ErrorAction) Did "remove events of $Source" }
    function Unregister-ScheduledTask { param($TaskName, $TaskPath, $Confirm) Did "remove task $TaskPath$TaskName" }
    function Enter-Lock { $script:Did += 'lock'; & $script:Meanwhile }
    function Read-Host { $script:Did += 'ask'; $script:Answer }
    $Yes = $false; $script:Answer = 'yes'; $script:Meanwhile = { }; [void]$Yes
    $rules = @($FirewallNames | ForEach-Object { "remove rule $_" })
    $stop = "stop machine $id"; $noStart = "remove task \$TaskStart"; $vmGoes = 'ask', 'lock', $stop, $noStart, "remove machine $id", "remove task \$TaskWatch"
    $whole = $vmGoes + 'remove nat CuttleNAT' + 'remove switch sw' + $rules + 'remove events of Cuttle'
    foreach ($c in @(
            @('all of it', '', { }, $whole, ''),
            @('beside others of the same names', '', { $Pc.OtherVms = @(Obj @{ Name = 'cuttle'; State = 'Running'; Id = 'o' }); $Pc.OtherSwitches = @(Obj @{ Name = 'CuttleNAT'; SwitchType = 'External'; Id = 'sw2' }) }, $whole, ''),
            @('a machine that does not go off', $stop, { }, @('ask', 'lock', $stop), 'it does not go). Nothing was deleted. Restart Windows'),
            @('a switch that does not go', 'remove switch sw', { }, @($vmGoes + 'remove nat CuttleNAT' + 'remove switch sw'), 'Run -Remove again'),
            @('a switch in use', '', { $Pc.OtherAdapters = @(Obj @{ VMName = 'other'; VMId = 'o'; SwitchName = 'CuttleNAT'; SwitchId = 'sw' }) }, $vmGoes, 'another machine uses it'),
            @('a switch that somebody changed', '', { $Pc.SwitchType = 'External' }, $vmGoes, 'somebody has changed it'),
            @('another answer', '', { $script:Answer = 'y' }, @('ask'), 'Nothing was deleted'),
            @('the watch took it down meanwhile', '', { $script:Meanwhile = { $Pc.Vm.State = 'Off' } }, @($whole | Where-Object { $_ -ne $stop }), ''),
            @('it is saved, so it is off', '', { $Pc.Vm.State = 'Saved' }, @($whole | Where-Object { $_ -ne $stop }), ''),
            @('it is another list by now', '', { $script:Meanwhile = { $Pc.Nat = @() } }, @('ask', 'lock'), 'has changed since that list')
        )) {
        $script:Answer = 'yes'; $script:Meanwhile = { }
        $Pc = New-Pc; $Pc.Vm.State = 'Running'; $Pc.Fails = $c[1]; $script:Did = @(); & $c[2]
        if ($c[4]) { Refuses "removing: $($c[0])" $c[4] { Invoke-Remove } } else { Invoke-Remove }
        Same "removed: $($c[0])" $script:Did $c[3]
    }
    # Its last words name what this machine had, and not the other kind.
    $S = $S.PSObject.Copy()
    foreach ($c in @('api-key', 'delete the API key', 'Claude token'), @('subscription', 'revoke the Claude token', 'API key')) {
        $script:Answer = 'yes'; $script:Meanwhile = { }; $Pc = New-Pc; $Pc.Fails = ''; $script:Did = @(); $script:Said = @(); $S.Mode = $c[0]
        Invoke-Remove
        $last = "$($script:Said[-1])"
        Same "the last words, $($c[0])" @(($last -clike "*$($c[1])*"), ($last -clike "*$($c[2])*"), ($last -like "*can stay on this PC's drive*"), ($last -like '*runner-token revoke*')) @($true, $false, $true, $true)
    }
}

# Its files: the settings go last, and the folder of the lock when that is open no more.
& {
    function Remove-EventLog { param($Source, $ErrorAction) $script:Did += "events of $Source" }
    function Exit-Lock { $script:Did += 'unlock' }
    function Get-ChildItem { }
    function Test-Path { param($LiteralPath, $PathType) $LiteralPath -in $Copy, $SettingsFile, $Disk, (Join-Path $Dir 'key'), $Dir, $Root }
    function Remove-Item { param($LiteralPath, [switch]$Recurse, [switch]$Force) $script:Did += Split-Path -Leaf $LiteralPath }
    foreach ($c in @($false, @('cuttle.vhdx', 'key', 'cuttle-hyperv.ps1', 'events of Cuttle', 'settings.json', 'unlock', 'Hyper-V', 'Cuttle')), @($true, @('cuttle.vhdx', 'key', 'cuttle-hyperv.ps1', 'unlock', 'Hyper-V', 'Cuttle'))) {
        $script:Did = @(); Remove-One @{ Kind = 'files'; Keep = $c[0] } $S
        Same "the files, with the settings kept: $($c[0])" $script:Did $c[1]
    }
}

# --- -Install as a whole: every part that does something only notes that it was called ---
Same 'the folder of the copy' (Split-Path $Copy) $Root
& {
    function Test-Path { param($LiteralPath) $LiteralPath -eq $Copy }
    Refuses 'a copy of an installation that is not known' "$Copy is there already" { Assert-Fresh }
}
& {
    function Did($what) { $script:Did += $what; if ($what -eq $script:Fails) { throw 'this belongs to the test' } }
    foreach ($f in 'New-PrivateFolder', 'Save-Copy', 'New-Network', 'New-Key', 'New-Seed', 'New-Machine', 'Start-VM', 'Wait-FirstSignIn', 'Stop-Machine', 'Wait-SignIn', 'Test-FromInside', 'Install-Cuttle', 'Enter-Lock', 'New-EventLog') {
        # In this block only: Set-Item would change the script's own function.
        . ([scriptblock]::Create("function $f { Did '$f' }"))
    }
    function New-Task { param($name) Did $name; $Pc.Tasks += Task $name }
    function New-Key { Did 'New-Key'; 'ssh-ed25519 A b' }
    # What is written is what is read later; and the mark that both tasks are there comes after both.
    function Save-Settings($s) { Assert-Settings (ConvertTo-Json $s | ConvertFrom-Json); if ($s.Ready) { Did "ready after $($Pc.Tasks.Count)" } }
    # The look from inside is at a machine that is on.
    function Test-FromInside { $Pc.Vm.State = 'Running'; Did 'Test-FromInside' }
    function Stop-AtOnce($v) { Did "turn off $($v.Id)"; if ($script:Ignores) { throw 'it is still Running' } }
    function Remove-EmptyFolder($path) { Did "away: $(Split-Path -Leaf $path)" }
    function Exit-Lock { Did 'unlock' }
    function Get-SourceLog { }
    function Get-Reach { '10.10.10.0/24', '203.0.113.128/25', '198.51.100.9/32' }
    foreach ($f in 'Assert-Admin', 'Assert-Secret', 'Assert-Pc', 'Start-Process', 'Start-Sleep', 'Remove-Item') { . ([scriptblock]::Create("function $f { }")) }
    # The second time: while the image was looked at, something of Cuttle's names has come.
    function Assert-Fresh { $script:Looks++; if ($script:Looks -eq 2 -and $script:Fails -eq 'Assert-Fresh') { throw 'this belongs to the test' } }
    function Assert-Folders { if ($script:Fails -eq 'Assert-Folders') { throw 'this belongs to the test' } }
    function Assert-File { param($name, $path) $path }
    function Get-Sum { 'sum' }
    function Find-Sum { 'sum' }
    function Get-Content { param($LiteralPath, [switch]$Raw) if ($LiteralPath -like '*.yaml') { [IO.File]::ReadAllText($LiteralPath) } else { 'x' } }
    function Get-FileHash { param($InputStream, $Algorithm) Obj @{ Hash = $IsoSum } }
    function Invoke-Fresh { param($commands) $script:Fresh += $commands; $first = @($commands -split '[ ;()]+' | Where-Object { $_ -ne 'exit' })[0]; Did "fresh: $first"; 0 }
    function Invoke-Guest { @{ Code = $script:RunnerCode; Out = 'the runner speaks'; Err = '' } }
    function Assert-Guest { param($what, $r) $r.Out }
    function Send-Secret { param($file, $name) Did "secret $name" }
    $Server = 'https://c.test:8443'; $CuttleAddress = '10.0.0.7'; $Resolver = '1.1.1.1'; $Archive = 'C:\cuttle_1_linux_amd64.tar.gz'; $Sums = 'C:\sums'; $TokenFile = 'C:\token'; $KeyFile = 'C:\key'; $RootCert = ''
    [void]($Server, $CuttleAddress, $Resolver, $Archive, $Sums, $TokenFile, $KeyFile, $RootCert)
    $Iso = [IO.Path]::GetTempFileName(); $env:SSH_CONNECTION = ''
    # Both folders are new here.
    $made = 'New-PrivateFolder', 'Enter-Lock', 'New-PrivateFolder', 'Save-Copy', 'New-EventLog', 'New-Network', 'New-Key', 'New-Seed', 'New-Machine', 'fresh: Test-All'
    $whole = $made + 'Start-VM', 'Wait-FirstSignIn', 'Stop-Machine', 'fresh: Remove-Installer', $TaskWatch, 'fresh: Test-All', 'Start-VM', 'Wait-SignIn', 'Test-FromInside', 'Install-Cuttle', $TaskStart, 'ready after 2', 'secret runner-token', 'secret anthropic-key'
    $anew = '*Take away what is there, then begin anew*'; $on = '*still on, with the runner''s token and the Anthropic API key in it. Now delete C:\token and C:\key*'
    try {
        foreach ($c in @(
                @('to its end', '', 0, $whole, '', @()),
                @('no folder', 'New-PrivateFolder', 0, @('New-PrivateFolder'), 'belongs to the test', @('nothing on this PC was changed.')),
                @('somebody else made the folder', 'Assert-Folders', 0, @('New-PrivateFolder'), 'belongs to the test', @('nothing on this PC was changed.')),
                @('something has come meanwhile', 'Assert-Fresh', 0, @('New-PrivateFolder', 'Enter-Lock', 'unlock', 'away: Cuttle'), 'belongs to the test', @('nothing on this PC was changed.')),
                @('another installation is at work', 'Enter-Lock', 0, @('New-PrivateFolder', 'Enter-Lock', 'unlock', 'away: Cuttle'), 'belongs to the test', @('nothing on this PC was changed.')),
                @('no copy, so no machine', 'Save-Copy', 0, $made[0..3], 'belongs to the test', @($anew)),
                @('it reaches this PC from inside', 'Test-FromInside', 0, @($whole[0..($whole.Count - 6)] + "turn off $id"), 'belongs to the test', @($anew)),
                @('nor does Windows turn it off then', 'Test-FromInside', 0, @($whole[0..($whole.Count - 6)] + "turn off $id"), "belongs to the test`nThe machine must be off, and Windows doesn't turn it off (it is still Running). Restart Windows", @($anew)),
                @('stopped before the secrets', 'Install-Cuttle', 0, $whole[0..($whole.Count - 5)], 'belongs to the test', @($anew)),
                @('stopped at the first secret', 'secret runner-token', 0, $whole[0..($whole.Count - 2)], 'belongs to the test', @($on, $anew)),
                @('a runner that does not run', '', 3, $whole, 'does not run', @($on, $anew))
            )) {
            $Pc = New-Pc; $Pc.Tasks = @(); $script:Did = @(); $script:Fresh = @(); $script:Looks = 0; $script:Fails = $c[1]; $script:Ignores = $c[0] -like 'nor does*'; $script:RunnerCode = $c[2]; $script:Changed = $false; $script:Handed = ''
            # The folder of the lab's PC may be there; this is about a new one.
            function Test-Path { $false }
            if ($c[4]) { Refuses "installing: $($c[0])" $c[4] { Invoke-Install } } else { Invoke-Install }
            Same "installed: $($c[0])" $script:Did $c[3]
            if (-not $c[1]) { Same "what its own looks leave out: $($c[0])" $script:Fresh @("exit (Test-All (Read-Settings) 'its disks', 'its DVD drives', 'Cuttle-Start', 'the installation', 'Cuttle-Watch')", 'Remove-Installer; exit 0', "exit (Test-All (Read-Settings) 'Cuttle-Start', 'the installation')") }
            $way = @(Get-WayOut)
            if ($c[4]) { Same "the way out: $($c[0])" (@(0..($way.Count - 1) | ForEach-Object { $way[$_] -like @($c[5])[$_] }) + $way.Count) (@($c[5] | ForEach-Object { $true }) + @($c[5]).Count) }
        }
        $Mode = 'subscription'; $script:Handed = 'x'; Same 'the way out, with a subscription' ("$(Get-WayOut)" -like "*the runner's token and the Claude token in it*") $true; $Mode = 'api-key'
        $script:Changed = $false; $script:Handed = ''; Same 'the way out: nothing begun' (Get-WayOut) 'nothing on this PC was changed.'
    } finally { [IO.File]::Delete($Iso) }
}

# --- -Start, -Watch and -Update, with a clock that only Start-Sleep moves ---
& {
    function Assert-Admin { }
    $script:Now = [datetime]'2030-01-01T12:00:00'
    function Get-Date { $script:Now }
    function Start-Sleep { param($Seconds) $script:Now = $script:Now.AddSeconds($Seconds); $script:Slept += $Seconds; if ($script:Slept -ge $script:HealsAfter) { $Pc.Acl = @(Get-Rules $S) } }
    function Get-CimInstance { param($ClassName, $Filter) if ($Filter) { Obj @{ TcpipNetbiosOptions = $Pc.Netbios } } else { Obj @{ LastBootUpTime = $script:Boot } } }
    function Read-Settings { if ($script:NoSettings) { throw 'no settings' }; $script:S }
    function Enter-Lock { param($seconds) if ($script:Taken) { $script:Did += "wait $seconds"; $script:Now = $script:Now.AddSeconds($seconds); throw 'at work' }; $script:Did += 'lock' }
    function Write-EventLog { param($LogName, $Source, $EventId, $EntryType, $Message) $script:Did += "event $EventId"; $script:Events += $Message }
    function Start-VM { param($Name) $script:Did += "start $Name"; $Pc.Vm.State = $script:Becomes; if ($script:StartFails) { throw 'no memory' } }
    # GoesAfter: so many tries to turn it off are refused, as while it shuts down for somebody else.
    function Stop-VM { param($VM, [switch]$TurnOff, [switch]$Force, $Confirm)
        if (-not $TurnOff) { throw 'it must not be asked' }
        if ($script:Tries++ -eq 0) { $script:Did += "turn off $(if ($VM -eq $Pc.Vm) { 'ours' } else { 'ANOTHER' })" }
        if ($script:Tries -le $script:GoesAfter) { throw "its state`nforbids it" }; $VM.State = 'Off' }
    $open = { $Pc.Acl = @() }
    $kept = $S
    $off = 'lock', 'turn off ours', 'event 3'
    foreach ($c in @(
            # What; is it on; what is changed; what is done; how it ends; seconds slept
            @('watch', 'all is right', 'Running', { }, @('lock'), '', 0),
            @('watch', 'it is off, and a rule is gone', 'Off', $open, @('lock'), '', 0),
            @('watch', 'a rule is gone', 'Running', $open, $off, '', 10),
            @('watch', 'wrong for a moment', 'Running', { & $open; $script:HealsAfter = 10 }, @('lock'), '', 10),
            @('watch', 'its own task is gone', 'Running', { $Pc.Tasks = @($Pc.Tasks[0]) }, $off, '', 10),
            @('watch', 'a setting that cannot be read', 'Running', { $Pc.HostAdapter = @() }, $off, '', 10),
            @('watch', 'the settings cannot be read', 'Running', { $script:NoSettings = $true }, $off, '', 0),
            @('watch', 'nor can the disks', 'Running', { $script:NoSettings = $true; $script:NoDisks = $true }, $off, '', 0),
            @('watch', 'beside another of its name', 'Running', { & $open; $Pc.OtherVms = @(Obj @{ Name = 'cuttle'; State = 'Running'; Id = 'o' }) }, $off, '', 10),
            @('watch', 'it shuts down for somebody else just now', 'Running', { & $open; $script:GoesAfter = 3 }, $off, '', 13),
            @('watch', 'it is paused', 'Paused', $open, $off, '', 10),
            @('watch', 'it is starting', 'Starting', $open, $off, '', 10),
            @('watch', 'it is saved', 'Saved', $open, @('lock'), '', 0),
            @('watch', 'somebody else may have changed the folder', 'Running', { $Pc.RootFaults = @('x') }, @('turn off ours', 'event 3'), '', 0),
            @('watch', 'what must be cannot be told', 'Running', { $script:S = Obj @{ VmId = $id; Ready = $true } }, $off, '', 10),
            @('watch', 'an installation is at work', 'Running', { $script:S.Ready = $false; $Pc.Tasks = @($Pc.Tasks[1]); $script:Taken = $true }, @('wait 0', 'event 5', "wait $LockSeconds"), '', 0),
            @('watch', 'an installation is at work, and a rule is gone', 'Running', { & $open; $script:S.Ready = $false; $Pc.Tasks = @($Pc.Tasks[1]) }, $off, '', 10),
            @('watch', 'an installation is at work, and its own task is gone', 'Running', { $script:S.Ready = $false; $Pc.Tasks = @() }, $off, '', 10),
            @('watch', 'the installation was cut off before its mark', 'Running', { $script:S.Ready = $false }, @('lock'), '', 0),
            @('watch', 'the task that starts it is gone', 'Running', { $Pc.Tasks = @($Pc.Tasks[1]) }, $off, '', 10),
            @('watch', 'it cannot be stopped', 'Running', { & $open; $script:GoesAfter = 1000 }, @('lock', 'turn off ours', 'event 4'), 'still on', 30),
            @('watch', 'Hyper-V does not answer', 'Running', { $script:NoVms = $true }, @('lock', 'event 4'), 'no answer', 0),
            @('watch', 'the lock is taken, and a rule is gone', 'Running', { & $open; $script:Taken = $true }, @('wait 0', 'event 5', "wait $LockSeconds", 'turn off ours', 'event 3'), '', 10),
            @('start', 'all is right', 'Off', { }, @('lock', 'start cuttle', 'event 1'), '', 0),
            @('start', 'it is on', 'Running', { }, @('lock'), '', 0),
            @('start', 'a rule is gone', 'Off', $open, @('lock', 'event 2'), 'the rules on its adapter', 0),
            @('start', 'a rule is gone and it is on', 'Running', $open, @($off + 'event 2'), 'the rules on its adapter', 10),
            @('start', 'the same just after Windows has started', 'Running', { & $open; $script:Boot = $script:Now }, @($off + 'event 2'), 'the rules on its adapter', 10),
            @('start', 'it is on, and wrong for a moment', 'Running', { & $open; $script:HealsAfter = 10 }, @('lock'), '', 10),
            @('start', 'it is on and cannot be stopped', 'Running', { & $open; $script:GoesAfter = 1000 }, @('lock', 'turn off ours', 'event 4', 'event 2'), 'the rules on its adapter', 30),
            @('start', 'it is paused at once', 'Off', { $script:Becomes = 'Paused' }, @('lock', 'start cuttle', 'turn off ours', 'event 3', 'event 2'), 'It is Paused', 0),
            @('start', 'Hyper-V refuses', 'Off', { $script:Becomes = 'Off'; $script:StartFails = $true }, @('lock', 'start cuttle', 'event 2'), 'no memory', 0),
            @('start', 'Hyper-V does not answer', 'Off', { $script:NoVms = $true }, @('lock', 'event 2'), 'no answer', 0),
            @('start', 'somebody else may have changed the folder', 'Off', { $Pc.RootFaults = @('x') }, @('event 2'), 'Nothing in it is used', 0),
            @('start', 'the installation is not complete', 'Off', { $script:S.Ready = $false; $Pc.Tasks = @($Pc.Tasks[1]) }, @('lock', 'event 2'), "$TaskStart is missing", 0),
            @('start', 'the installation was cut off before its mark', 'Off', { $script:S.Ready = $false }, @('lock', 'event 2'), 'was not finished: -Remove, then -Install', 0),
            @('start', 'nobody would watch it', 'Off', { $Pc.Tasks = @($Pc.Tasks[0]) }, @('lock', 'event 2'), "$TaskWatch is missing", 0),
            @('start', 'the task that watches it is off', 'Off', { $Pc.Tasks[1].State = 'Disabled' }, @('lock', 'event 2'), "$TaskWatch, OFF", 0),
            @('start', 'the lock is taken', 'Off', { $script:Taken = $true }, @("wait $LockSeconds", 'event 2'), 'at work', 0),
            @('start', 'the settings cannot be read', 'Off', { $script:NoSettings = $true }, @('lock', 'event 2'), 'no settings', 0),
            @('start', 'the settings cannot be read and it is on', 'Running', { $script:NoSettings = $true }, @('lock', 'event 2'), 'no settings', 0),
            @('start', 'Windows has just started, and is ready soon', 'Off', { & $open; $script:Boot = $script:Now; $script:HealsAfter = 10 }, @('lock', 'start cuttle', 'event 1'), '', 10),
            @('start', 'Windows has just started, and a rule is gone', 'Off', { & $open; $script:Boot = $script:Now.AddMinutes(-9) }, @('lock', 'event 2'), 'the rules on its adapter', 60)
        )) {
        $script:S = $kept.PSObject.Copy()
        $Pc = New-Pc; $Pc.Vm.State = $c[2]; $script:Did = @(); $script:Events = @(); $script:Slept = 0; $script:Boot = $script:Now.AddDays(-1)
        $script:Becomes = 'Running'; $script:StartFails = $false; $script:HealsAfter = [int]::MaxValue
        $script:GoesAfter = $script:Tries = 0; $script:NoSettings = $script:Taken = $script:NoDisks = $script:NoVms = $false
        function Get-VM { param($Name) if ($script:NoVms) { throw 'no answer' }; @($Pc.Vm) + $Pc.OtherVms | Where-Object { $_ } }
        function Get-VMHardDiskDrive { param($VMName, $VM) if ($script:NoDisks) { throw 'no disks' }; $(if (-not $VM -or $VM -eq $Pc.Vm) { $Pc.Disks } else { 'D:\theirs.vhdx' }) | ForEach-Object { Obj @{ Path = $_ } } }
        & $c[3]
        $do = if ($c[0] -eq 'watch') { { Invoke-Watch } } else { { Invoke-Start } }
        if ($c[5]) { Refuses "$($c[0]): $($c[1])" $c[5] $do } else { & $do }
        Same "$($c[0]), done: $($c[1])" $script:Did $c[4]
        Same "$($c[0]), slept: $($c[1])" $script:Slept $c[6]
        # What the log says last is how the machine is.
        if ($script:Did -contains 'event 2') {
            $is = if ($script:NoVms) { "*Whether it is on can't be told.*" } elseif ($Pc.Vm.State -eq 'Off') { '*was not started. It stays off*' } else { "*it is on. $TaskWatch looks at it*" }
            Same "$($c[0]), the log says how it is: $($c[1])" ($script:Events[-1] -like $is) $true
        }
        if ($script:Did -contains 'event 4' -and -not $script:NoVms) { Same "$($c[0]), the log says what ends it: $($c[1])" ([bool]@($script:Events -like '*(it is still Running: its state forbids it). Restart Windows, which ends it.*')) $true }
        foreach ($e in $script:Events) { if ($e -like '*was shut*' -or $e -like '*was turned*' -or $e -like '*It stays off*') { Same "$($c[0]), the log says the way back: $($c[1])" ($e -like "*stays off until Windows is restarted or somebody runs*$Copy -Start*") $true } }
        if ("$($script:Did)" -like '*event 3*' -and -not $script:NoSettings -and -not $Pc.RootFaults -and $Pc.Acl.Count -eq 0) { Same "$($c[0]), the log says why: $($c[1])" ("$($script:Events)" -replace '(?s).*(the rules on its adapter: .{13}).*', '$1') 'the rules on its adapter: is missing: I' }
    }

    # Asked to shut down, by -Install and -Update
    foreach ($c in @(
            @('it does', { $script:Goes = 5 }, '', 5),
            @('it is off', { $Pc.Vm.State = 'Off' }, '', 0),
            @('it ignores that', { }, "The machine doesn't shut down. Restart Windows, which ends it.", 181),
            @('Windows refuses', { $script:Asked = 'throw' }, "The machine doesn't shut down (its service is off). Restart Windows, which ends it.", 0),
            @('that fails', { $script:Asked = 'Failed' }, "The machine doesn't shut down. Restart Windows, which ends it.", 0)
        )) {
        function Stop-VM { param($Name, [switch]$TurnOff, [switch]$Force, $Confirm, [switch]$AsJob) if ($Name -ne $VmName -or $TurnOff -or -not $AsJob) { throw 'not that way' }; if ($script:Asked -eq 'throw') { throw 'its service is off' }; Obj @{ State = $script:Asked } }
        function Start-Sleep { param($Seconds) $script:Now = $script:Now.AddSeconds($Seconds); $script:Slept += $Seconds; if ($script:Slept -ge $script:Goes) { $Pc.Vm.State = 'Off' } }
        $Pc = New-Pc; $Pc.Vm.State = 'Running'; $script:Slept = 0; $script:Goes = [int]::MaxValue; $script:Asked = 'Running'; $script:NoVms = $false
        & $c[1]
        if ($c[2]) { Refuses "asked to shut down: $($c[0])" $c[2] { Stop-Machine } } else { Stop-Machine; Same "asked to shut down: $($c[0])" $Pc.Vm.State 'Off' }
        Same "asked to shut down, slept: $($c[0])" $script:Slept $c[3]
    }

    # -Update
    $script:S = $kept
    $keep = $Archive, $Sums
    $Archive = 'C:\cuttle_2_linux_amd64.tar.gz'; $Sums = 'C:\sums'; [void]($Archive, $Sums, $keep)
    function Test-Path { $true }
    function Assert-File { param($name, $path) $path }
    function Get-Content { "$('a' * 64)  cuttle_2_linux_amd64.tar.gz" }
    function Get-Sum { $script:Sum }
    function Update-Copy { $script:Did += 'copy' }
    function Wait-SignIn { $script:Did += 'sign in' }
    function Stop-Machine { $script:Did += 'stop'; $Pc.Vm.State = 'Off' }
    function Send-File { param($file, $sum) $script:Did += 'send'; if ($script:CutOff) { throw 'not whole' } }
    function Assert-Guest { param($what, $r) if ($r.Code) { throw "$what failed" }; $r.Out }
    function Invoke-Guest { param($command, $inputFile, $seconds, [switch]$Show)
        $code = 0
        if ($command -like 'sudo sh guest-setup.sh hyperv https://c.test:8443 api-key 10.0.0.7 1.1.1.1') { $script:Did += 'setup'; if ($script:Restarts) { $script:Restarts--; $code = 3; if ($script:Breaks) { $Pc.Acl = @() } } }
        elseif ($command -like '*restart cuttle-runner') { $script:Did += 'restart the runner' }
        @{ Code = $code; Out = ''; Err = '' } }
    $whole = 'lock', 'copy', 'sign in', 'send', 'setup', 'restart the runner'
    foreach ($c in @(
            @('all of it', { }, $whole, ''),
            @('it is off', { $Pc.Vm.State = 'Off' }, (@('lock', 'copy', 'start cuttle') + $whole[2..5]), ''),
            @('a rule is gone', $open, @('lock'), 'nothing was updated'),
            @('another file', { $script:Sum = 'b' * 64 }, @(), "isn't the file"),
            @('cut off', { $script:CutOff = $true }, $whole[0..3], 'not whole'),
            @('the setup wants a restart', { $script:Restarts = 1 }, @('lock', 'copy', 'sign in', 'send', 'setup', 'stop', 'start cuttle', 'sign in', 'setup', 'restart the runner'), ''),
            @('a rule is gone at that restart', { $script:Restarts = 1; $script:Breaks = $true }, @('lock', 'copy', 'sign in', 'send', 'setup', 'stop'), 'was not started')
        )) {
        $Pc = New-Pc; $Pc.Vm.State = 'Running'; $script:Did = @(); $script:Sum = 'a' * 64; $script:CutOff = $script:Breaks = $script:NoSettings = $script:Taken = $script:NoDisks = $script:NoVms = $false; $script:Restarts = 0; $script:Becomes = 'Running'; $script:StartFails = $false
        & $c[1]
        if ($c[3]) { Refuses "update: $($c[0])" $c[3] { Invoke-Update } } else { Invoke-Update }
        Same "updated: $($c[0])" $script:Did $c[2]
    }
}

Microsoft.PowerShell.Management\Remove-Item Function:\Write-Host
Same 'what would have reached Windows' $script:Reached @()
if ($script:Failed) { Write-Host "$script:Failed failed"; exit 1 }
Write-Host 'all passed'
exit 0
