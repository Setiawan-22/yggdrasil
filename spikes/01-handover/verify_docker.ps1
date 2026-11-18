$ErrorActionPreference = "Stop"

$ImageName = "ygg-spike01-server:latest"
$ContainerName = "ygg-spike01-e2e"
$BaseUrl = "http://127.0.0.1:18081"

Push-Location $PSScriptRoot
try {
    docker rm -f $ContainerName 2>$null | Out-Null

    Write-Host "Building Docker image $ImageName..."
    docker build -t $ImageName .
    if ($LASTEXITCODE -ne 0) {
        throw "docker build failed with exit code $LASTEXITCODE"
    }

    Write-Host "Starting container $ContainerName on 127.0.0.1:18081 -> :8080..."
    docker run -d --name $ContainerName -p 18081:8080 $ImageName | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "docker run failed with exit code $LASTEXITCODE"
    }

    try {
        # 1. Wait for /healthz readiness
        $initialHealth = $null
        for ($i = 0; $i -lt 50; $i++) {
            try {
                $resp = Invoke-WebRequest -Uri "$BaseUrl/healthz" -UseBasicParsing -TimeoutSec 2
                if ($resp.StatusCode -eq 200) {
                    $initialHealth = $resp.Content | ConvertFrom-Json
                    break
                }
            } catch {
                Start-Sleep -Milliseconds 100
            }
        }
        if ($null -eq $initialHealth) {
            throw "Server did not become healthy on $BaseUrl/healthz"
        }

        $oldPid = [int]$initialHealth.pid
        if ($oldPid -le 1 -or $initialHealth.version -ne "v1.0.0" -or $initialHealth.os -ne "linux") {
            throw "Unexpected initial /healthz response: $($initialHealth | ConvertTo-Json -Compress)"
        }
        Write-Host "[PASS] Initial /healthz: pid=$oldPid version=$($initialHealth.version) os=$($initialHealth.os)"

        # 2. Start concurrent 3s /slow request and 50ms /healthz polling loop (fresh TCP per request)
        $slowJob = Start-Job -ScriptBlock {
            param($Url)
            Add-Type -AssemblyName System.Net.Http -ErrorAction SilentlyContinue
            $handler = [System.Net.Http.HttpClientHandler]::new()
            $client = [System.Net.Http.HttpClient]::new($handler)
            $client.Timeout = [TimeSpan]::FromSeconds(15)
            $sw = [System.Diagnostics.Stopwatch]::StartNew()
            try {
                $msg = [System.Net.Http.HttpRequestMessage]::new([System.Net.Http.HttpMethod]::Get, "$Url/slow")
                $msg.Headers.ConnectionClose = $true
                $resp = $client.SendAsync($msg).GetAwaiter().GetResult()
                $body = $resp.Content.ReadAsStringAsync().GetAwaiter().GetResult()
                $sw.Stop()
                [PSCustomObject]@{
                    StatusCode = [int]$resp.StatusCode
                    Body       = $body
                    ElapsedSec = $sw.Elapsed.TotalSeconds
                    Error      = $null
                }
            } catch {
                $sw.Stop()
                [PSCustomObject]@{
                    StatusCode = 0
                    Body       = ""
                    ElapsedSec = $sw.Elapsed.TotalSeconds
                    Error      = $_.Exception.Message
                }
            } finally {
                $client.Dispose()
                $handler.Dispose()
            }
        } -ArgumentList $BaseUrl

        $pollJob = Start-Job -ScriptBlock {
            param($Url)
            Add-Type -AssemblyName System.Net.Http -ErrorAction SilentlyContinue
            $handler = [System.Net.Http.HttpClientHandler]::new()
            $client = [System.Net.Http.HttpClient]::new($handler)
            $client.Timeout = [TimeSpan]::FromSeconds(5)
            $results = [System.Collections.Generic.List[object]]::new()
            $deadline = (Get-Date).AddSeconds(5)
            try {
                while ((Get-Date) -lt $deadline) {
                    try {
                        $msg = [System.Net.Http.HttpRequestMessage]::new([System.Net.Http.HttpMethod]::Get, "$Url/healthz")
                        $msg.Headers.ConnectionClose = $true
                        $resp = $client.SendAsync($msg).GetAwaiter().GetResult()
                        $body = $resp.Content.ReadAsStringAsync().GetAwaiter().GetResult()
                        $json = $body | ConvertFrom-Json
                        $results.Add([PSCustomObject]@{
                            StatusCode = [int]$resp.StatusCode
                            PID        = [int]$json.pid
                            Version    = [string]$json.version
                            Error      = $null
                        })
                    } catch {
                        $results.Add([PSCustomObject]@{
                            StatusCode = 0
                            PID        = 0
                            Version    = ""
                            Error      = $_.Exception.Message
                        })
                    }
                    Start-Sleep -Milliseconds 50
                }
            } finally {
                $client.Dispose()
                $handler.Dispose()
            }
            return $results
        } -ArgumentList $BaseUrl

        # Wait ~700ms so /slow is guaranteed in-flight inside oldPid
        Start-Sleep -Milliseconds 700

        Write-Host "Atomically swapping /app/server -> v2.0.0 and sending 1st SIGUSR2 via docker kill..."
        docker exec -u 0 $ContainerName sh -c "cp /app/server-v2 /app/server.next && mv /app/server.next /app/server"
        if ($LASTEXITCODE -ne 0) {
            throw "Atomic binary swap failed"
        }
        docker kill -s USR2 $ContainerName | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "docker kill -s USR2 failed"
        }

        Wait-Job -Job $slowJob, $pollJob | Out-Null
        $slowResult = Receive-Job -Job $slowJob
        $pollResults = @(Receive-Job -Job $pollJob)
        Remove-Job -Job $slowJob, $pollJob

        # 3. Verify in-flight /slow
        if ($null -ne $slowResult.Error -or $slowResult.StatusCode -ne 200) {
            throw "In-flight /slow failed: status=$($slowResult.StatusCode) error=$($slowResult.Error)"
        }
        $slowJson = $slowResult.Body | ConvertFrom-Json
        if ([int]$slowJson.pid -ne $oldPid -or $slowJson.version -ne "v1.0.0" -or $slowResult.ElapsedSec -lt 2.8) {
            throw "Unexpected /slow result: pid=$($slowJson.pid) version=$($slowJson.version) elapsed=$($slowResult.ElapsedSec)"
        }
        Write-Host ("[PASS] In-flight /slow completed: status=200 pid={0} version={1} elapsed={2:N2}s" -f $slowJson.pid, $slowJson.version, $slowResult.ElapsedSec)

        # 4. Verify zero failed /healthz requests during polling & transition to v2.0.0
        $pollFailures = @($pollResults | Where-Object { $_.StatusCode -ne 200 -or $null -ne $_.Error })
        if ($pollResults.Count -lt 20) {
            throw "Too few /healthz poll samples: $($pollResults.Count)"
        }
        if ($pollFailures.Count -gt 0) {
            throw "Observed $($pollFailures.Count) failed /healthz requests during handover: $($pollFailures[0] | ConvertTo-Json -Compress)"
        }
        $v2Samples = @($pollResults | Where-Object { $_.PID -ne $oldPid -and $_.Version -eq "v2.0.0" })
        if ($v2Samples.Count -eq 0) {
            throw "Polling never observed new v2.0.0 PID after SIGUSR2"
        }
        $newPid = [int]$v2Samples[-1].PID
        Write-Host "[PASS] Continuous /healthz polling: total=$($pollResults.Count) failures=0 old_pid=$oldPid -> new_pid=$newPid (v2.0.0)"

        # 5. Verify old_pid exited cleanly with zero zombies and container is running
        $psLines = docker exec $ContainerName ps -o pid=,ppid=,stat=,comm=
        if ($LASTEXITCODE -ne 0) {
            throw "docker exec ps failed"
        }
        $zombies = @($psLines | Where-Object { $_ -match '^\s*\d+\s+\d+\s+Z' })
        if ($zombies.Count -gt 0) {
            throw "Zombie process detected after 1st handover: $($zombies -join '; ')"
        }
        $oldStillAlive = @($psLines | Where-Object { $_ -match "^\s*$oldPid\s+" })
        if ($oldStillAlive.Count -gt 0) {
            throw "Old PID $oldPid still present after drain: $($oldStillAlive -join '; ')"
        }
        $newRunning = @($psLines | Where-Object { $_ -match "^\s*$newPid\s+" })
        if ($newRunning.Count -eq 0) {
            throw "New PID $newPid not found in container ps"
        }
        Write-Host "[PASS] Process table clean after 1st handover (old_pid=$oldPid gone, new_pid=$newPid running, zombies=0)"

        # 6. Verify 2nd SIGUSR2 upgrade via pidfile inside container
        Write-Host "Sending 2nd SIGUSR2 via container pidfile..."
        docker exec $ContainerName sh -c 'kill -USR2 "$(cat /var/run/ygg/server.pid)"'
        if ($LASTEXITCODE -ne 0) {
            throw "2nd kill -USR2 failed"
        }

        $thirdPid = 0
        for ($i = 0; $i -lt 50; $i++) {
            $resp = Invoke-WebRequest -Uri "$BaseUrl/healthz" -UseBasicParsing -TimeoutSec 2 -Headers @{ Connection = "close" }
            if ($resp.StatusCode -ne 200) {
                throw "2nd upgrade /healthz returned status $($resp.StatusCode)"
            }
            $h = $resp.Content | ConvertFrom-Json
            if ([int]$h.pid -ne $newPid) {
                $thirdPid = [int]$h.pid
                break
            }
            Start-Sleep -Milliseconds 100
        }
        if ($thirdPid -le 1 -or $thirdPid -eq $newPid) {
            throw "2nd SIGUSR2 upgrade did not transition to a 3rd PID"
        }

        # Give 2nd old parent a brief moment to exit and get reaped by PID 1
        Start-Sleep -Milliseconds 300
        $psLines2 = docker exec $ContainerName ps -o pid=,ppid=,stat=,comm=
        $zombies2 = @($psLines2 | Where-Object { $_ -match '^\s*\d+\s+\d+\s+Z' })
        if ($zombies2.Count -gt 0) {
            throw "Zombie process detected after 2nd handover: $($zombies2 -join '; ')"
        }
        Write-Host "[PASS] 2nd SIGUSR2 handover succeeded: pid $newPid -> pid $thirdPid (zombies=0)"

        # 7. Clean container shutdown
        Write-Host "Stopping container gracefully with docker stop -t 10..."
        docker stop -t 10 $ContainerName | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "docker stop failed with exit code $LASTEXITCODE"
        }
        $exitCode = (docker inspect $ContainerName --format "{{.State.ExitCode}}").Trim()
        if ($exitCode -ne "0") {
            throw "Expected container ExitCode 0 on graceful stop, got $exitCode"
        }
        Write-Host "[PASS] Container exited cleanly with ExitCode=0"

        Write-Host "`n--- Container Logs (last 15 lines) ---"
        docker logs --tail 15 $ContainerName
    } finally {
        docker rm -f $ContainerName 2>$null | Out-Null
    }

    $remaining = @(docker ps -a --filter "name=ygg-spike01-" --format "{{.Names}}")
    if ($remaining.Count -gt 0) {
        throw "Leaked test containers remain: $($remaining -join ', ')"
    }
    Write-Host "[PASS] Cleanup verified: no ygg-spike01-* containers remain."
} finally {
    Pop-Location
}
