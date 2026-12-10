"""Проверка собранного CLI и набора команд MCP, который требует студия."""
import json
import subprocess
import sys
import tempfile
from pathlib import Path


STUDIO_TOOLS = {
    "list_games", "get_profile_status", "search_lines", "get_line",
    "list_review", "compare_takes", "select_take", "get_audio",
    "list_dub_folders", "estimate_redub_folders", "start_job", "list_jobs",
    "get_job", "stop_job", "list_engines", "get_environment",
    "install_environment", "remove_engine", "list_preparations", "prepare_game",
    "list_steam_games", "inspect_steam_game", "prepare_steam_episode",
}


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
            assert "error" not in reply, reply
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
            request_id = 2
            tools = set()
            params = {}
            while True:
                page = send(process, "tools/list", params, request_id)
                tools.update(tool["name"] for tool in page["tools"])
                request_id += 1
                if not page.get("nextCursor"):
                    break
                params = {"cursor": page["nextCursor"]}
            assert not STUDIO_TOOLS - tools, sorted(STUDIO_TOOLS - tools)
            result = send(process, "tools/call", {"name": "list_games", "arguments": {}}, request_id)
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
