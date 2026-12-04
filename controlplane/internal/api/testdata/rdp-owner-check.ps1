# Run only as the approved limited interactive user in the isolated RDP fixture.
# Both platform users are synthetic; no real personal space is selected.
$ErrorActionPreference = 'Stop'
$root = '\\tsclient\OpsCairn'
$value = [IO.File]::ReadAllText($root + '\rdp-fixture.txt')

if ($value -eq 'synthetic-owner-rdp-product-fixture-a') {
    $own = 'a'
    $other = 'b'
} elseif ($value -eq 'synthetic-owner-rdp-product-fixture-b') {
    $own = 'b'
    $other = 'a'
} else {
    throw 'Synthetic source mismatch'
}

if ([IO.File]::Exists($root + '\only-user-' + $other + '.txt')) {
    throw 'Other user marker exposed'
}
if (-not [IO.File]::Exists($root + '\only-user-' + $own + '.txt')) {
    throw 'Own user marker missing'
}

[IO.File]::WriteAllText(
    $root + '\rdp-writeback.txt',
    $value,
    [Text.UTF8Encoding]::new($false)
)
