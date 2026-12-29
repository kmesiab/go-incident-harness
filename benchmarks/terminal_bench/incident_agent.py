"""Harbor agent that runs the incident harness in the Harbor task container.

Harbor starts the official task environment, applies the task agent timeout, and
grades with the task verifier after this agent returns. The harness attaches to
the container Harbor started (`environment.container`) and never starts,
reconfigures, or removes it.
"""

from __future__ import annotations

import asyncio
import os
import re
import signal
import shutil
from pathlib import Path

from harbor.agents.base import BaseAgent
from harbor.agents.installed.base import NonZeroAgentExitCodeError
from harbor.environments.base import BaseEnvironment
from harbor.environments.docker.docker import _sanitize_docker_compose_project_name
from harbor.models.agent.context import AgentContext

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
# Official Terminal-Bench 4.1 agent timeout on every task. Harbor enforces it by
# cancelling run(); the harness gets the same limit.
AGENT_TIMEOUT_SEC = 28800
# The harness requires max_iterations >= 1. This is high enough that the
# timeout ends the run first.
MAX_ITERATIONS = 100000
MIN_FREE_INODES = 100_000
MIN_FREE_BYTES = 5 * 1024**3
# Time the harness gets after SIGTERM to save its report before SIGKILL.
STOP_GRACE_SEC = 10

STATUS_LINE = re.compile(r"^run_id=\S+ status=(\S+)$", re.MULTILINE)


class IncidentHarnessAgent(BaseAgent):
    """Harbor passes `--model` as model_name. `--agent-kwarg reasoning_effort=max`
    sets agent.reasoning_effort; without it the provider default applies."""

    def __init__(self, *args, reasoning_effort: str | None = None, **kwargs):
        super().__init__(*args, **kwargs)
        self.reasoning_effort = reasoning_effort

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
        if not self.model_name:
            raise NonZeroAgentExitCodeError("harbor did not pass a model (--model)")
        binary = REPO / "bin" / "incident"
        prompt = REPO / "prompts" / "incident.md"
        for path in (binary, prompt):
            if not path.is_file():
                raise NonZeroAgentExitCodeError(f"missing {path}")

        _verify_host_storage()
        container = await _main_container(environment.session_id)
        if environment.task_env_config.network_mode.value == "public":
            await _verify_container_network(container)

        work = Path(self.logs_dir) / "incident"
        work.mkdir(parents=True, exist_ok=True)
        shutil.copy(prompt, work / "incident.md")
        (work / "run.yaml").write_text(
            harness_config(container, self.model_name, self.reasoning_effort)
        )

        log_path = work / "cli.log"
        with log_path.open("w") as log:
            code = await run_until_done(
                [str(binary), "run", "--config", "run.yaml", "--task", instruction],
                cwd=work,
                log=log,
            )
        status = parse_status(log_path.read_text())
        context.metadata = {
            "incident_exit": code,
            "incident_status": status,
            "harbor_container": container,
            "model": self.model_name,
            "reasoning_effort": self.reasoning_effort,
            "agent_timeout_sec": AGENT_TIMEOUT_SEC,
            "max_iterations": MAX_ITERATIONS,
        }
        check_exit(code, status, log_path)


def harness_config(container: str, model: str, reasoning_effort: str | None) -> str:
    effort = f"\n  reasoning_effort: {reasoning_effort}" if reasoning_effort else ""
    return f"""version: 1
sentinel: auto
agent:
  role: Senior DevOps Engineer
  model: {model}{effort}
  instructions: incident.md
environment:
  container: {container}
  shell: /bin/bash
  tools: []
repositories: []
credentials: {{}}
permissions: {{mode: read-only}}
limits: {{timeout: {AGENT_TIMEOUT_SEC}s, max_iterations: {MAX_ITERATIONS}, max_tokens: 0, max_output_bytes: 1048576}}
storage: {{driver: sqlite, path: ./data/runs.db}}
output: {{format: markdown, directory: ./reports}}
"""


async def run_until_done(argv: list[str], cwd: Path, log) -> int:
    """Run the harness in its own process group. If Harbor cancels run() (its
    agent timeout) or anything else interrupts it, stop the whole group and
    reap it before returning, so no harness or docker exec outlives the trial."""
    proc = await asyncio.create_subprocess_exec(
        *argv, cwd=cwd, stdout=log, stderr=asyncio.subprocess.STDOUT, start_new_session=True
    )
    try:
        return await proc.wait()
    finally:
        if proc.returncode is None:
            await asyncio.shield(stop_group(proc))


async def stop_group(proc: asyncio.subprocess.Process) -> None:
    for sig, wait in ((signal.SIGTERM, STOP_GRACE_SEC), (signal.SIGKILL, None)):
        try:
            os.killpg(proc.pid, sig)
        except ProcessLookupError:
            break
        try:
            await asyncio.wait_for(proc.wait(), wait)
            return
        except asyncio.TimeoutError:
            continue


def parse_status(log: str) -> str | None:
    found = STATUS_LINE.findall(log)
    return found[-1] if found else None


def check_exit(code: int, status: str | None, log_path: Path) -> None:
    """Exit 0 with a status is a finished investigation, complete or not; the
    verifier grades either. Anything else is a harness failure. Raising
    NonZeroAgentExitCodeError tells Harbor not to retry the trial."""
    if code == 0 and status:
        return
    tail = log_path.read_text()[-2000:]
    if status is None:
        raise NonZeroAgentExitCodeError(f"harness failed before starting a run (exit {code}): {tail}")
    raise NonZeroAgentExitCodeError(f"harness run ended with an error (exit {code}, status {status}): {tail}")


async def _docker(*args: str) -> str:
    proc = await asyncio.create_subprocess_exec(
        "docker", *args, stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.PIPE
    )
    out, err = await proc.communicate()
    if proc.returncode != 0:
        raise NonZeroAgentExitCodeError(err.decode() or out.decode() or "docker failed")
    return out.decode().strip()


async def _main_container(session_id: str) -> str:
    project = _sanitize_docker_compose_project_name(session_id)
    listing = await _docker(
        "ps",
        "--filter", f"label=com.docker.compose.project={project}",
        "--filter", "label=com.docker.compose.service=main",
        "--format", "{{.ID}}",
    )
    ids = listing.split()
    if len(ids) != 1:
        raise NonZeroAgentExitCodeError(f"expected one Harbor main container for project {project}, found {ids}")
    return ids[0]


async def _verify_container_network(container: str) -> None:
    """Fail before the model starts if a task that allows internet cannot reach HTTPS."""
    check = (
        "if command -v python3 >/dev/null 2>&1; then "
        "python3 -c 'import socket; socket.create_connection((\"pypi.org\", 443), timeout=10).close()'; "
        "elif command -v curl >/dev/null 2>&1; then curl -fsS --max-time 10 -o /dev/null https://pypi.org/; "
        "elif command -v bash >/dev/null 2>&1; then timeout 10 bash -c 'exec 3<>/dev/tcp/pypi.org/443'; "
        "else echo 'no network probe tool in container' >&2; exit 1; fi"
    )
    try:
        await _docker("exec", container, "/bin/sh", "-c", check)
    except NonZeroAgentExitCodeError as e:
        raise NonZeroAgentExitCodeError(
            f"container network preflight failed for {container}: cannot reach pypi.org:443 ({e})"
        ) from None


def _verify_host_storage() -> None:
    """Fail before the model starts if the Docker host is low on inodes or bytes."""
    target = Path("/var/lib/docker") if Path("/var/lib/docker").exists() else Path("/")
    st = os.statvfs(target)
    if st.f_favail < MIN_FREE_INODES:
        raise NonZeroAgentExitCodeError(f"{target}: {st.f_favail} free inodes (< {MIN_FREE_INODES})")
    if st.f_bavail * st.f_frsize < MIN_FREE_BYTES:
        raise NonZeroAgentExitCodeError(f"{target}: under {MIN_FREE_BYTES // 1024**3} GiB free")
