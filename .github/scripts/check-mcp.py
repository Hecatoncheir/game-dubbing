"""Проверка собранного CLI через стандартный транспорт MCP в пустом профиле."""
import json
import subprocess
import sys
import tempfile
from pathlib import Path


def send(process, method, params, request_id=None):
    message = {"jsonrpc": "2.0", "method": method, "params": params}
    if request_id is not None:
        message["id"] = request_id
    process.stdin.write(json.dumps(message) + "\n")
    process.stdin.flush()
    if request_id is None:
        return
    for line in process.stdout:
        reply = json.loads(line)
        if reply.get("id") == request_id:
            return reply["result"]
    raise RuntimeError(f"MCP завершился до ответа на {method}")


with tempfile.TemporaryDirectory() as temp:
    binary = Path(sys.argv[1]).resolve()
    with subprocess.Popen(
        [str(binary), "mcp", "--games", str(Path(temp) / "Games")],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, encoding="utf-8"
    ) as process:
        try:
            init = send(process, "initialize", {
                "protocolVersion": "2025-11-25", "capabilities": {},
                "clientInfo": {"name": "release-check", "version": "1"}
            }, 1)
            assert init["serverInfo"]["name"] == "game-dubbing"
            send(process, "notifications/initialized", {})
            result = send(process, "tools/call", {"name": "list_games", "arguments": {}}, 2)
            assert not result.get("isError"), result
            assert json.loads(result["content"][0]["text"]) == {"games": []}
        finally:
            process.stdin.close()
            try:
                process.wait(timeout=10)
            except subprocess.TimeoutExpired:
                process.kill()
                raise
        assert process.returncode == 0, process.returncode
