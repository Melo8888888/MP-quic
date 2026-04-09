#!/bin/bash
# Deploy sender to remote server
# Usage: ./scripts/deploy_sender.sh

set -e

SERVER="123.56.254.178"
SERVER_USER="root"
SERVER_PASS="2003N01Y27r"
PROJECT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
REMOTE_BIN="/root/sender"
REMOTE_LOG="/root/sender.log"
PORT="4242"
DATA_SIZE="52428800"  # 50MB

echo "=== Building sender for linux/amd64 ==="
cd "$PROJECT_DIR"
GOOS=linux GOARCH=amd64 go build -o bin/sender_linux_amd64 ./cmd/sender/
echo "Build OK"

echo "=== Uploading to $SERVER ==="
python3 << PYEOF
import paramiko
client = paramiko.SSHClient()
client.set_missing_host_key_policy(paramiko.AutoAddPolicy())
client.connect('$SERVER', username='$SERVER_USER', password='$SERVER_PASS', timeout=10)

# Kill existing sender
stdin, stdout, stderr = client.exec_command("pkill -f '/root/sender' 2>/dev/null; sleep 1")
stdout.read()
print("Killed existing sender")

# Upload binary
sftp = client.open_sftp()
sftp.put('$PROJECT_DIR/bin/sender_linux_amd64', '$REMOTE_BIN')
sftp.chmod('$REMOTE_BIN', 0o755)
sftp.close()
print("Binary uploaded")

# Start sender
cmd = "nohup $REMOTE_BIN -addr 0.0.0.0 -port $PORT -mp=true -size $DATA_SIZE > $REMOTE_LOG 2>&1 &"
stdin, stdout, stderr = client.exec_command(cmd)
stdout.read()

import time
time.sleep(2)

stdin, stdout, stderr = client.exec_command("ps aux | grep sender | grep -v grep")
out = stdout.read().decode().strip()
if out:
    print("Sender started successfully:")
    print(out)
else:
    stdin, stdout, stderr = client.exec_command("cat $REMOTE_LOG")
    print("Sender failed to start. Log:")
    print(stdout.read().decode())

client.close()
PYEOF

echo "=== Done ==="
echo "Sender running at $SERVER:$PORT"
echo "To receive: ./bin/receiver -addr $SERVER:$PORT -mp=true"
