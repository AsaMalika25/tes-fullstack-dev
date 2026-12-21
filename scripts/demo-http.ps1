# Jalankan server di terminal pertama: go run ./cmd/server
$ErrorActionPreference = 'Stop'
$base = 'http://127.0.0.1:8080'
$batchNo = 'BATCH-' + [guid]::NewGuid().ToString('N').Substring(0, 12)
$body = @{
    batch_no = $batchNo
    documents = @(
        @{ document_no = 'INV-001'; payload = @{ amount = 150000 } },
        @{ document_no = 'INV-002'; payload = @{ amount = 250000; fail_first = $true } }
    )
} | ConvertTo-Json -Depth 5

$batch = Invoke-RestMethod -Method Post -Uri "$base/batches" -ContentType 'application/json' -Body $body
Write-Host "1. Batch dibuat: $batchNo"
try {
    Invoke-RestMethod -Method Post -Uri "$base/batches/$batchNo/process" | Out-Null
    throw 'Demo seharusnya menghasilkan penolakan pertama untuk INV-002.'
} catch {
    if ($_.Exception.Response.StatusCode.value__ -ne 502) { throw }
    Write-Host '2. HTTP 502 yang disengaja: INV-002 gagal pada percobaan pertama.'
}

$current = Invoke-RestMethod -Uri "$base/batches/$batchNo/documents"
$doc1 = $current.documents | Where-Object { $_.document_no -eq 'INV-001' }
$doc2 = $current.documents | Where-Object { $_.document_no -eq 'INV-002' }
if ($doc1.status -ne 'PROCESSING' -or $doc2.status -ne 'FAILED') { throw 'Status awal demo tidak sesuai.' }

$cb1 = @{ callback_id = "event-$batchNo-1"; document_id = $doc1.id; status = 'SUCCESS'; attempt_count = 1 } | ConvertTo-Json
Invoke-RestMethod -Method Post -Uri "$base/callbacks" -ContentType 'application/json' -Body $cb1 | Out-Null
Invoke-RestMethod -Method Post -Uri "$base/callbacks" -ContentType 'application/json' -Body $cb1 | Out-Null
Write-Host '3. Callback SUCCESS INV-001 dikirim dua kali; efeknya tetap satu.'

Invoke-RestMethod -Method Post -Uri "$base/batches/$batchNo/retry"
Invoke-RestMethod -Method Post -Uri "$base/batches/$batchNo/process" | Out-Null
$cb2 = @{ callback_id = "event-$batchNo-2"; document_id = $doc2.id; status = 'SUCCESS'; attempt_count = 2 } | ConvertTo-Json
Invoke-RestMethod -Method Post -Uri "$base/callbacks" -ContentType 'application/json' -Body $cb2 | Out-Null

$late = @{ callback_id = "late-$batchNo"; document_id = $doc1.id; status = 'FAILED'; attempt_count = 1 } | ConvertTo-Json
Invoke-RestMethod -Method Post -Uri "$base/callbacks" -ContentType 'application/json' -Body $late | Out-Null
$final = Invoke-RestMethod -Uri "$base/batches/$batchNo"
if ($final.status -ne 'COMPLETED' -or $final.counts.SUCCESS -ne 2) { throw 'Hasil akhir demo tidak sesuai.' }
Write-Host '4. Selesai: kedua dokumen SUCCESS. FAILED terlambat diabaikan.'
$final | ConvertTo-Json -Depth 5
