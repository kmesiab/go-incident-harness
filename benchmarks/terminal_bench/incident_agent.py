"""Harbor external agent that runs the incident harness inside the Harbor task container.

Harbor starts the official task environment and grades it with the task verifier.
This agent runs `incident run` on the host and points the harness Docker calls at
the Harbor task container, so the harness does not start a second container.
"""

from __future__ import annotations

import asyncio
import os
import shutil
from pathlib import Path

from harbor.agents.base import BaseAgent
from harbor.environments.base import BaseEnvironment
from harbor.environments.docker.docker import _sanitize_docker_compose_project_name
from harbor.models.agent.context import AgentContext

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
# Model and reasoning effort match the Terminal-Bench 4.1 leaderboard entry for
# DeepSeek V4.1 Flash 1214 (Claude Code, reasoning effort max, 56.97%).
MODEL = "deepseek/deepseek-v4.1-flash-1214"
REASONING_EFFORT = "max"
# Official Terminal-Bench 4.1 agent timeout on every task.
AGENT_TIMEOUT_SEC = 28800
# Harness requires max_iterations >= 1. This value is high enough that the
# official 28800-second timeout ends the run first.
MAX_ITERATIONS = 100000
MIN_FREE_INODES = 100_000
MIN_FREE_BYTES = 5 * 1024**3


class IncidentHarnessAgent(BaseAgent):
    @staticmethod
    def name() -> str:
        return "incident-harness"

    def version(self) -> str | None:
        return None

    async def setup(self, environment: BaseEnvironment) -> None:
        return None

    async def run(
        self,
        instruction: str,
        environment: BaseEnvironment,
        context: AgentContext,
    ) -> None:
        binary = REPO / "bin" / "incident"
        if not binary.is_file():
            raise RuntimeError(f"harness binary missing: {binary}")
        prompt = REPO / "prompts" / "incident.md"
        if not prompt.is_file():
            raise RuntimeError(f"harness prompt missing: {prompt}")

        _verify_host_storage()
        container = await _main_container(environment.session_id)
        public_network = _expects_public_network(environment)
        if public_network:
            await _ensure_inventory_network()
            await _verify_container_network(container)
        network_policy = "public" if public_network else "none"

        work = Path(self.logs_dir) / "incident"
        work.mkdir(parents=True, exist_ok=True)
        shutil.copy(prompt, work / "incident.md")
        (work / "instruction.md").write_text(instruction)

        image = await _image_id(container)
        config = f"""version: 1
sentinel: auto
agent:
  role: Senior DevOps Engineer
  model: {MODEL}
  reasoning_effort: {REASONING_EFFORT}
  instructions: incident.md
environment:
  image: {image}
  user: root
  shell: /bin/bash
  network: {network_policy}
  tools: []
  packages: []
repositories: []
credentials: {{}}
permissions: {{mode: read-only}}
limits: {{timeout: {AGENT_TIMEOUT_SEC}s, max_iterations: {MAX_ITERATIONS}, max_tokens: 0, max_output_bytes: 1048576}}
storage: {{driver: sqlite, path: ./data/runs.db}}
output: {{format: markdown, directory: ./reports}}
"""
        (work / "run.yaml").write_text(config)

        shim_dir = work / "shim-bin"
        shim_dir.mkdir(exist_ok=True)
        shutil.copy(HERE / "docker", shim_dir / "docker")
        (shim_dir / "docker").chmod(0o755)

        env = dict(os.environ)
        env["PATH"] = str(shim_dir) + ":" + env.get("PATH", "")
        env["HARBOR_TASK_CONTAINER"] = container
        env["HARBOR_SHIM_STATE"] = str(work / "shim-state")
        Path(env["HARBOR_SHIM_STATE"]).mkdir(exist_ok=True)

        log_path = work / "cli.log"
        with log_path.open("w") as log:
            proc = await asyncio.create_subprocess_exec(
                str(binary),
                "run",
                "--config",
                "run.yaml",
                "--task",
                instruction,
                cwd=work,
                env=env,
                stdout=log,
                stderr=asyncio.subprocess.STDOUT,
            )
            code = await proc.wait()
        context.metadata = {
            "incident_exit": code,
            "harbor_container": container,
            "model": MODEL,
            "reasoning_effort": REASONING_EFFORT,
            "agent_timeout_sec": AGENT_TIMEOUT_SEC,
            "max_iterations": MAX_ITERATIONS,
        }



async def _ensure_inventory_network() -> None:
    """Create the Docker network whose name the harness copies into inventory.

    The harness rejects the names bridge, host, and default, and it accepts
    none or an operator-provisioned network name. The shim does not attach the
    Harbor task container to this network. The name is only the text the model
    sees as "network policy". Harbor's default task network mode is public.
    """
    proc = await asyncio.create_subprocess_exec(
        "/usr/bin/docker",
        "network",
        "inspect",
        "--format",
        "{{.Name}} {{.Driver}} {{.Internal}}",
        "public",
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.PIPE,
    )
    out, err = await proc.communicate()
    if proc.returncode == 0:
        fields = out.decode().split()
        if fields[:2] != ["public", "bridge"] or (len(fields) > 2 and fields[2] == "true"):
            raise RuntimeError(f"docker network public is not a non-internal bridge: {out.decode().strip()}")
        return
    created = await asyncio.create_subprocess_exec(
        "/usr/bin/docker",
        "network",
        "create",
        "--driver",
        "bridge",
        "public",
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.PIPE,
    )
    _, cerr = await created.communicate()
    if created.returncode != 0:
        raise RuntimeError(cerr.decode() or "failed to create docker network public")

async def _docker(*args: str) -> str:
    proc = await asyncio.create_subprocess_exec(
        "/usr/bin/docker",
        *args,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.PIPE,
    )
    out, err = await proc.communicate()
    if proc.returncode != 0:
        raise RuntimeError(err.decode() or out.decode() or "docker failed")
    return out.decode().strip()


async def _main_container(session_id: str) -> str:
    project = _sanitize_docker_compose_project_name(session_id)
    listing = await _docker(
        "ps",
        "--filter",
        f"label=com.docker.compose.project={project}",
        "--filter",
        "label=com.docker.compose.service=main",
        "--format",
        "{{.ID}}",
    )
    ids = [line for line in listing.splitlines() if line.strip()]
    if len(ids) != 1:
        raise RuntimeError(
            f"expected one Harbor main container for project {project}, found {ids}"
        )
    return ids[0]


async def _image_id(container: str) -> str:
    return await _docker("inspect", "--format", "{{.Image}}", container)


def _expects_public_network(environment: BaseEnvironment) -> bool:
    policy = getattr(environment, "_network_policy", None)
    mode = getattr(getattr(policy, "network_mode", None), "value", None)
    if mode == "no_network":
        return False
    cfg = getattr(environment, "task_env_config", None)
    if getattr(cfg, "allow_internet", None) is False:
        return False
    return True


async def _verify_container_network(container: str) -> None:
    """Fail fast if a public task container cannot resolve DNS and reach HTTPS."""
    check = (
        "if command -v python3 >/dev/null 2>&1; then "
        "python3 -c 'import socket; socket.create_connection((\"pypi.org\", 443), timeout=10).close()'; "
        "elif command -v curl >/dev/null 2>&1; then "
        "curl -fsS --max-time 10 -o /dev/null https://pypi.org/; "
        "elif command -v bash >/dev/null 2>&1; then "
        "timeout 10 bash -c 'exec 3<>/dev/tcp/pypi.org/443'; "
        "else echo 'no network probe tool in container' >&2; exit 1; fi"
    )
    proc = await asyncio.create_subprocess_exec(
        "/usr/bin/docker",
        "exec",
        container,
        "/bin/sh",
        "-c",
        check,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.PIPE,
    )
    out, err = await proc.communicate()
    if proc.returncode != 0:
        detail = (err.decode() or out.decode()).strip()
        raise RuntimeError(
            f"container network preflight failed for {container}: cannot reach pypi.org:443 ({detail})"
        )


def _verify_host_storage() -> None:
    """Fail fast if the host filesystem backing Docker is low on inodes or bytes."""
    target = Path("/var/lib/docker") if Path("/var/lib/docker").exists() else Path("/")
    st = os.statvfs(target)
    free_inodes = st.f_favail
    free_bytes = st.f_bavail * st.f_frsize
    if free_inodes < MIN_FREE_INODES:
        raise RuntimeError(
            f"host storage preflight failed on {target}: {free_inodes} free inodes (< {MIN_FREE_INODES})"
        )
    if free_bytes < MIN_FREE_BYTES:
        raise RuntimeError(
            f"host storage preflight failed on {target}: {free_bytes // (1024**3)} GiB free (< {MIN_FREE_BYTES // (1024**3)} GiB)"
        )
