# Tests of cuttle-hyperv.ps1 without Hyper-V, in Windows PowerShell 5.1: its reckoning, and -Verify against
# a PC of made-up answers (taken from a real one), with each setting broken alone. It changes nothing.
. (Join-Path $PSScriptRoot 'cuttle-hyperv.ps1')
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
    Same 'a real file' @(Get-FileFaults "$t\f" 'file' '') @()
    Same 'a real key that inherits' @(Get-FileFaults "$t\f" 'key' '') @("$t\f: it takes over the rights of the folder above")
    [void](New-Item -ItemType Junction -Path "$t\link" -Value "$t\in")
    Same 'a link' @(Get-FileFaults "$t\link" 'folder' '') @("$t\link is a link")
    # ssh-keygen gives its files to the person who runs it.
    $keep = $Dir; $Dir = "$t\in"
    try { Same 'the text of a new key' ((New-Key) -match '^ssh-ed25519 \S+ \S+\z') $true } finally { $Dir = $keep }
    Same 'a new key' @(Get-FileFaults "$t\in\key" 'key' '') @()
    Same 'its public half' @(Get-FileFaults "$t\in\key.pub" 'file' '') @()
    # A PowerShell of its own, with the script as this one has it.
    $keep = $Copy; $Copy = "$t\cuttle-hyperv.ps1"
    try {
        Same 'the end of a fresh one' (Invoke-Fresh 'exit 7') 7
        Same 'it has the functions' (Invoke-Fresh "if (Test-Address '192.0.2.7') { exit 5 }") 5
        Same 'its fault' (Invoke-Fresh "Stop-Here 'this line belongs to the test'; exit 0") 100
        Same 'a command that fails in it' (Invoke-Fresh "Get-Item 'C:\no such file'; exit 0") 100
        Same 'the copy' ([IO.File]::ReadAllText($Copy) -ceq [IO.File]::ReadAllText((Join-Path $PSScriptRoot 'cuttle-hyperv.ps1'))) $true
        Same "the copy's list" @(Get-FileFaults $Copy 'file' '') @()
    } finally { $Copy = $keep }
} finally { if (Test-Path "$t\link") { [IO.Directory]::Delete("$t\link") }; if (Test-Path $t) { [IO.Directory]::Delete($t, $true) } }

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
    HostAddress = '172.31.254.1'; GuestAddress = '172.31.254.2'; Denied = @($AlwaysDenied) + '203.0.113.0/24'; SwitchId = 'sw'; VmId = $id; MadeRoot = $true }
$alias = 'vEthernet (CuttleNAT)'
function New-Pc {
    return @{
        Service = 'Running'; Products = @(); Center = @()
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
        Adapters = @(Obj @{ VMName = 'cuttle'; SwitchName = 'CuttleNAT'; MacAddressSpoofing = 'Off'; DhcpGuard = 'On'; RouterGuard = 'On'; PortMirroringMode = 'None' }); OtherAdapters = @()
        Acl = @(Get-Rules $S); PlainAcl = @(); Disks = @($Disk); Dvd = @(); Com = @('', ''); Gpu = @(); Dda = @(); Files = @()
    }
}
# These stand in for Windows's own: a function goes before a cmdlet of the same name.
function Get-Service { Obj @{ Status = $Pc.Service } }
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
function Get-VMSwitch { param($Name) Obj @{ Name = 'CuttleNAT'; SwitchType = $Pc.SwitchType; Id = 'sw' } }
function Get-NetNat { $Pc.Nat }
function Get-NetNatStaticMapping { $Pc.Mappings }
function Get-VM { param($Name) $Pc.Vm }
function Get-VMSnapshot { param($VMName) $Pc.Snapshots }
function Get-VMFirmware { param($VMName) $Pc.Firmware }
function Get-VMProcessor { param($VMName) Obj @{ ExposeVirtualizationExtensions = $Pc.Nested } }
function Get-VMIntegrationService { param($VMName) $Pc.Services }
function Get-VMNetworkAdapterExtendedAcl { param($VMName) $Pc.Acl }
function Get-VMNetworkAdapterAcl { param($VMName) $Pc.PlainAcl }
function Get-VMHardDiskDrive { param($VMName) $Pc.Disks | ForEach-Object { Obj @{ Path = $_ } } }
function Get-VMDvdDrive { param($VMName) $Pc.Dvd }
function Get-VMComPort { param($VMName) $Pc.Com | ForEach-Object { Obj @{ Path = $_ } } }
function Get-VMGpuPartitionAdapter { param($VMName) $Pc.Gpu }
function Get-VMAssignableDevice { param($VMName) $Pc.Dda }
function Get-FileFaults { param($path) if ($path -eq $Dir) { $Pc.Files } }
function Get-ChildItem { }
$script:Said = @()
function Write-Host { param($Object) $script:Said += "$Object" }
function Wrong { $script:Said = @(); $n = Test-All $S; return @($n) + @($script:Said | Where-Object { $_ -like '  WRONG*' } | ForEach-Object { $_.Substring(9) }) }

$Pc = New-Pc
$good = Wrong
if ("$good" -ne '0') { Tell ($script:Said -join "`n") }
Same 'a PC as it must be' $good @(0)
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
        @('devices of this PC in it', { $Pc.Gpu = @(1) }), @('devices of this PC in it', { $Pc.Dda = @(Obj @{ LocationPath = 'PCI' }) }), @('who may open its files', { $Pc.Files = @('x') })
    )) {
    $Pc = New-Pc; & $c[1]
    $want = @(1) + $c[0]
    $seen[$c[0]] = 1
    Same "broken: $($c[0]) by$($c[1])" (Wrong) $want
}
Same 'settings that no test breaks' @($names | Where-Object { -not $seen[$_] }) @()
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
$script:Listed = @('cuttle.vhdx', 'key', 'settings.json')
function Get-ChildItem { $script:Listed | ForEach-Object { Obj @{ Name = $_; FullName = "$Dir\$_"; PSIsContainer = $false } } }
function Kinds($r) { return (@($r.Mine | ForEach-Object { $_.Kind }) -join ' ') + ' / ' + $r.Not.Count + $(if (@($r.Mine | Where-Object { $_.Kind -eq 'files' -and $_.Keep })) { ', the settings stay' }) }
$all = 'vm rule rule rule rule nat switch files / 0'
foreach ($c in @(
        @('all of it', { }, $all),
        @('cut off before the machine had a number', { $script:T.VmId = '' }, $all),
        @('another machine of that name', { $Pc.Vm.Id = [guid]::NewGuid() }, 'rule rule rule rule nat switch files / 1'),
        @('the same, and ours never was', { $script:T.VmId = ''; $Pc.Disks = @('D:\theirs.vhdx') }, 'rule rule rule rule nat switch files / 1'),
        @('a disk of somebody else in ours', { $Pc.Disks += 'D:\theirs.vhdx' }, 'vm rule rule rule rule nat switch files / 1'),
        @('a rule for another adapter', { $Pc.Fw[1].InterfaceAlias = @('Ethernet') }, 'vm rule rule rule nat switch files / 1'),
        @('a NAT for another network', { $Pc.Nat[0].InternalIPInterfaceAddressPrefix = '10.9.0.0/24' }, 'vm rule rule rule rule switch files / 1'),
        @('another switch of that name', { $script:T.SwitchId = 'other' }, 'vm rule rule rule rule nat files / 1'),
        @('a switch that is a way out', { $Pc.SwitchType = 'External' }, 'vm rule rule rule rule nat files / 1'),
        @('a switch that another machine uses', { $Pc.OtherAdapters = @(Obj @{ VMName = 'other'; SwitchName = 'CuttleNAT' }) }, 'vm rule rule rule rule nat files / 1, the settings stay'),
        @("somebody's file", { $script:Listed += 'notes.txt' }, 'vm rule rule rule rule nat switch files / 1')
    )) {
    $Pc = New-Pc; $script:T = $S.PSObject.Copy(); $script:Listed = @('cuttle.vhdx', 'key', 'settings.json')
    & $c[1]
    Same "remove: $($c[0])" (Kinds (Get-Remains $script:T)) $c[2]
}

Remove-Item Function:\Write-Host
if ($script:Failed) { Write-Host "$script:Failed failed"; exit 1 }
Write-Host 'all passed'
exit 0
