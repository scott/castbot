"""Keep file tools inside the workspace and route commands through castbot-toolrun.

The pinned Cast runtime starts a command with the runtime environment and
opens any absolute path. This module is loaded from sitecustomize before
that runtime imports its tools. Commands stay attached to the helper so the
runtime can stop them. File tools read and list through the helper, which
opens the path without following a swapped symlink. This file does not copy
secret values into a command.
"""

from __future__ import annotations

import os
import signal
import stat
import sys
import threading

_HELPER = os.environ.get("CASTBOT_TOOLRUN", "/usr/local/bin/castbot-toolrun")
_BLOCKED = ("/proc", "/sys", "/dev", "/app/.cast", "/app/.castlet")
_INSTALLED = False
_SPAWN_DEPTH = threading.local()


def roots():
    """Agent directory, install prefix, per-agent temp, and CASTBOT_READ_ROOTS."""
    found = []
    for key in ("CAST_AGENT_PATH", "CAST_AGENT_DIR"):
        value = os.environ.get(key, "").strip()
        if value:
            found.append(value)
    if not found:
        found.append("/app/agent")
    extra = os.environ.get("CASTBOT_READ_ROOTS", "").strip()
    if extra:
        found.extend(part for part in extra.split(":") if part)
    else:
        found.extend(["/app/.local", "/app/.agent-tmp"])
    return found


def _blocked(path):
    path = os.path.abspath(path)
    for prefix in _BLOCKED:
        if path == prefix or path.startswith(prefix + os.sep):
            return True
    return False


def _inside(root, path):
    root = os.path.abspath(root)
    path = os.path.abspath(path)
    if path == root:
        return True
    try:
        return os.path.commonpath([root, path]) == root
    except ValueError:
        return False


def allow_path(file_path, allowed):
    """Absolute path inside a root, after symlinks. Raises OSError otherwise."""
    if not isinstance(file_path, str) or file_path == "" or "\x00" in file_path or "\n" in file_path or "\r" in file_path:
        raise OSError("path refused")
    cleaned = []
    for root in allowed:
        if not isinstance(root, str) or root == "" or "\x00" in root:
            continue
        if not os.path.isabs(root):
            continue
        real = os.path.realpath(root)
        if _blocked(real):
            continue
        if real not in cleaned:
            cleaned.append(real)
    if not cleaned:
        raise OSError("path refused")
    raw = file_path
    if not os.path.isabs(raw):
        raw = os.path.join(cleaned[0], raw)
    resolved = os.path.realpath(raw)
    if _blocked(resolved):
        raise OSError("path refused")
    for root in cleaned:
        if _inside(root, resolved):
            return resolved
    raise OSError("path refused")


def _explicit_env(caller):
    """Environment for a caller that passed env=.

    The helper receives hashes of the runtime environment and the owner's
    opt-in list. A name that already has the same value is not a new value.
    """
    import hashlib

    env = dict(caller)
    lines = []
    for key, value in os.environ.items():
        if key in ("CASTBOT_TOOL_PARENT", "CASTBOT_TOOL_EXPLICIT"):
            continue
        if not isinstance(key, str) or not isinstance(value, str):
            continue
        if "\n" in key or "\t" in key or "=" in key:
            continue
        digest = hashlib.sha256(value.encode()).hexdigest()
        lines.append(key + "\t" + digest)
    env["CASTBOT_TOOL_PARENT"] = "\n".join(lines)
    env["CASTBOT_TOOL_EXPLICIT"] = "1"
    if "CASTBOT_TOOL_SECRET_NAMES" in os.environ:
        env["CASTBOT_TOOL_SECRET_NAMES"] = os.environ["CASTBOT_TOOL_SECRET_NAMES"]
    else:
        env.pop("CASTBOT_TOOL_SECRET_NAMES", None)
    return env


def _helper():
    return os.environ.get("CASTBOT_TOOLRUN", _HELPER)


def _is_helper(argv0):
    if not isinstance(argv0, str) or argv0 == "":
        return False
    helper = _helper()
    if argv0 == helper:
        return True
    if not os.path.isabs(argv0):
        return False
    try:
        return os.path.realpath(argv0) == os.path.realpath(helper)
    except OSError:
        return False


def _in_spawn():
    return getattr(_SPAWN_DEPTH, "n", 0) > 0


def _enter_spawn():
    _SPAWN_DEPTH.n = getattr(_SPAWN_DEPTH, "n", 0) + 1


def _leave_spawn():
    _SPAWN_DEPTH.n = max(0, getattr(_SPAWN_DEPTH, "n", 1) - 1)


def _patch_subprocess():
    import subprocess

    real = subprocess.Popen

    class IsolatedPopen(real):
        def __init__(self, args, *popenargs, **kwargs):
            shell = kwargs.pop("shell", False)
            kwargs.pop("preexec_fn", None)
            kwargs.pop("user", None)
            kwargs.pop("group", None)
            kwargs.pop("extra_groups", None)
            explicit = "env" in kwargs and kwargs.get("env") is not None
            if explicit:
                kwargs["env"] = _explicit_env(kwargs["env"])
            helper = _helper()
            if isinstance(args, (list, tuple)) and args and _is_helper(str(args[0])):
                argv = list(args)
            elif shell:
                if isinstance(args, (list, tuple)):
                    script = args[0] if args else ""
                else:
                    script = "" if args is None else str(args)
                argv = [helper, "--", "/bin/bash", "-c", script]
            elif isinstance(args, str):
                argv = [helper, "--", args]
            else:
                argv = [helper, "--", *list(args or [])]
            kwargs["shell"] = False
            _enter_spawn()
            try:
                super().__init__(argv, *popenargs, **kwargs)
            finally:
                _leave_spawn()

        def terminate(self):
            if self.poll() is not None:
                return
            try:
                super().send_signal(signal.SIGTERM)
            except ProcessLookupError:
                return

        def kill(self):
            # The helper is the process the runtime can signal. It stops the
            # command group. A direct kill would remove the helper and leave
            # the group running.
            self.terminate()

    subprocess.Popen = IsolatedPopen


def _refuse_exec(*_args, **_kwargs):
    raise OSError("command refused")


def _wrap_spawn(real):
    def wrapped(path, argv, env, *args, **kwargs):
        if _in_spawn() or real is None:
            return real(path, argv, env, *args, **kwargs)
        helper = _helper()
        tail = list(argv[1:]) if argv else []
        new_argv = [helper, "--", path, *tail]
        clean_env = _explicit_env(env) if env is not None else env
        return real(helper, new_argv, clean_env, *args, **kwargs)

    return wrapped


def _patch_os():
    import subprocess

    def _system(command):
        return subprocess.call(command, shell=True)

    os.system = _system
    for name in ("execve", "execv", "execvp", "execvpe"):
        if hasattr(os, name):
            setattr(os, name, _refuse_exec)
    # Python 3.13 starts subprocesses with posix_spawn. Refusing that call
    # would refuse the helper itself. Direct calls are sent through the helper.
    for name in ("posix_spawn", "posix_spawnp"):
        real = getattr(os, name, None)
        if real is not None:
            setattr(os, name, _wrap_spawn(real))


def _file_bytes(path):
    import subprocess

    proc = subprocess.run(
        [_helper(), "--file", "read", "--", path],
        capture_output=True,
        timeout=30,
    )
    if proc.returncode != 0:
        raise OSError("path refused")
    return proc.stdout


def _workspace_root():
    """Return the resolved agent workspace directory only (never read-only extra roots)."""
    for key in ("CAST_AGENT_PATH", "CAST_AGENT_DIR"):
        value = os.environ.get(key, "").strip()
        if value:
            root = os.path.realpath(value)
            if not _blocked(root) and os.path.isdir(root):
                return root
            raise OSError("path refused")
    root = os.path.realpath("/app/agent")
    if _blocked(root) or not os.path.isdir(root):
        raise OSError("path refused")
    return root


def _castwork_gid():
    try:
        import grp

        return grp.getgrnam("castwork").gr_gid
    except Exception:
        return None


def _share_fd(fd, directory):
    mode = 0o2770 if directory else 0o660
    try:
        os.fchmod(fd, mode)
    except OSError:
        pass
    gid = _castwork_gid()
    if gid is None:
        return
    try:
        os.fchown(fd, -1, gid)
    except OSError:
        pass


def _open_dir_nofollow(root, rel_parts, create=False):
    """Walk rel_parts beneath root without following any symlink component.

    Returns an open directory file descriptor. Caller must close it.
    """
    dirfd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC)
    cur = root
    try:
        for part in rel_parts:
            if part in ("", ".", "..") or os.sep in part or "\x00" in part:
                raise OSError("path refused")
            cur = os.path.join(cur, part)
            if _blocked(cur):
                raise OSError("path refused")
            try:
                nxt = os.open(
                    part,
                    os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC,
                    dir_fd=dirfd,
                )
            except FileNotFoundError:
                if not create:
                    raise
                try:
                    os.mkdir(part, 0o770, dir_fd=dirfd)
                except FileExistsError:
                    pass
                nxt = os.open(
                    part,
                    os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC,
                    dir_fd=dirfd,
                )
                _share_fd(nxt, True)
            os.close(dirfd)
            dirfd = nxt
        return dirfd
    except Exception:
        os.close(dirfd)
        raise


def _workspace_rel_parts(file_path):
    """Return (root, parts) strictly inside the agent workspace or raise OSError."""
    if not isinstance(file_path, str) or not file_path.strip():
        raise OSError("file_path is required")
    if "\x00" in file_path or "\n" in file_path or "\r" in file_path:
        raise OSError("file_path contains a control character")
    root = _workspace_root()
    candidate = file_path if os.path.isabs(file_path) else os.path.join(root, file_path)
    candidate = os.path.normpath(candidate)
    if _blocked(candidate) or not _inside(root, candidate) or candidate == root:
        raise OSError("path is outside the agent workspace")
    rel = os.path.relpath(candidate, root)
    parts = rel.split(os.sep)
    if not parts or any(part in ("", ".", "..") for part in parts):
        raise OSError("path is outside the agent workspace")
    return root, parts


def _resolve_workspace_strict(file_path, create_parents=False, err_cls=OSError):
    """Strictly confine workspace file writes/edits to the agent root without following symlinks."""
    try:
        root, parts = _workspace_rel_parts(file_path)
    except OSError as exc:
        raise err_cls("Error: " + str(exc) + ".") from exc
    try:
        parent_fd = _open_dir_nofollow(root, parts[:-1], create=create_parents)
    except FileNotFoundError as exc:
        raise err_cls("Error: File not found.") from exc
    except OSError as exc:
        raise err_cls("Error: Path is outside the agent workspace or uses a symlink.") from exc
    name = parts[-1]
    try:
        try:
            st = os.lstat(name, dir_fd=parent_fd)
        except FileNotFoundError:
            st = None
        if st is not None:
            if stat.S_ISLNK(st.st_mode):
                raise err_cls("Error: Refusing to follow a symlink.")
            if stat.S_ISDIR(st.st_mode):
                raise err_cls("Error: Path is a directory.")
    finally:
        os.close(parent_fd)
    return root, os.path.join(root, *parts)


def _read_workspace_text(destination, max_bytes=8 * 1024 * 1024, err_cls=OSError):
    try:
        root, parts = _workspace_rel_parts(destination)
        parent_fd = _open_dir_nofollow(root, parts[:-1], create=False)
    except FileNotFoundError as exc:
        raise err_cls("Error: File not found.") from exc
    except OSError as exc:
        raise err_cls("Error: Path is outside the agent workspace or uses a symlink.") from exc
    name = parts[-1]
    fd = None
    try:
        fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC, dir_fd=parent_fd)
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise err_cls("Error: Path is not a regular file.")
        chunks = []
        total = 0
        while True:
            chunk = os.read(fd, 65536)
            if not chunk:
                break
            total += len(chunk)
            if total > max_bytes:
                raise err_cls(
                    f"Error: File is over the {max_bytes} byte limit and was not edited."
                )
            chunks.append(chunk)
    except FileNotFoundError as exc:
        raise err_cls("Error: File not found.") from exc
    except OSError as exc:
        raise err_cls(f"Error: Could not read file: {exc.strerror or exc}.") from exc
    finally:
        if fd is not None:
            os.close(fd)
        os.close(parent_fd)
    try:
        return b"".join(chunks).decode("utf-8")
    except UnicodeDecodeError as exc:
        raise err_cls("Error: File is not UTF-8 text and was not edited.") from exc


def _write_workspace_bytes(destination, data, err_cls=OSError):
    try:
        root, parts = _workspace_rel_parts(destination)
        parent_fd = _open_dir_nofollow(root, parts[:-1], create=False)
    except OSError as exc:
        raise err_cls("Error: Path is outside the agent workspace or uses a symlink.") from exc
    name = parts[-1]
    tmp = f".{name}.{os.urandom(8).hex()}.tmp"
    created_tmp = False
    try:
        try:
            st = os.lstat(name, dir_fd=parent_fd)
        except FileNotFoundError:
            st = None
        if st is not None:
            if stat.S_ISLNK(st.st_mode):
                raise err_cls("Error: Refusing to follow a symlink.")
            if stat.S_ISDIR(st.st_mode):
                raise err_cls("Error: Path is a directory.")
        fd = os.open(
            tmp,
            os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC,
            0o660,
            dir_fd=parent_fd,
        )
        created_tmp = True
        try:
            _share_fd(fd, False)
            view = memoryview(data)
            while view:
                written = os.write(fd, view)
                if written <= 0:
                    raise OSError("short write")
                view = view[written:]
            os.fsync(fd)
        finally:
            os.close(fd)
        try:
            st2 = os.lstat(name, dir_fd=parent_fd)
        except FileNotFoundError:
            st2 = None
        if st2 is not None and stat.S_ISLNK(st2.st_mode):
            raise err_cls("Error: Refusing to follow a symlink.")
        os.replace(tmp, name, src_dir_fd=parent_fd, dst_dir_fd=parent_fd)
        created_tmp = False
    finally:
        if created_tmp:
            try:
                os.unlink(tmp, dir_fd=parent_fd)
            except OSError:
                pass
        os.close(parent_fd)


def _patch_paths(mod):
    def resolve(file_path):
        return allow_path(file_path, roots())

    mod.resolve_agent_file = resolve
    if hasattr(mod, "resolve_workspace_file"):
        err_cls = getattr(mod, "WorkspacePathError", OSError)

        def resolve_workspace(file_path, *, create_parents=False):
            return _resolve_workspace_strict(
                file_path, create_parents=create_parents, err_cls=err_cls
            )

        mod.resolve_workspace_file = resolve_workspace


def _patch_files(mod):
    err_cls = getattr(mod, "WorkspacePathError", OSError)
    max_bytes = getattr(mod, "MAX_WRITE_BYTES", 8 * 1024 * 1024)

    def resolve_workspace(file_path, *, create_parents=False):
        return _resolve_workspace_strict(
            file_path, create_parents=create_parents, err_cls=err_cls
        )

    def read_text(destination):
        return _read_workspace_text(destination, max_bytes=max_bytes, err_cls=err_cls)

    def write_bytes(destination, data):
        return _write_workspace_bytes(destination, data, err_cls=err_cls)

    mod.resolve_workspace_file = resolve_workspace
    mod._read_text = read_text
    mod._write_bytes = write_bytes


def _patch_read(mod):
    tool = getattr(mod, "read_tool", None)
    fn = getattr(tool, "func", None)
    if not callable(fn):
        return

    def wrapped(file_path, offset=0, limit=100):
        try:
            raw = _file_bytes(file_path)
            text = raw.decode("utf-8", errors="replace")
        except (OSError, UnicodeError) as exc:
            return "Error reading file: " + str(exc)
        lines = text.splitlines(keepends=True)
        start = offset if isinstance(offset, int) and offset > 0 else 0
        count = limit if isinstance(limit, int) and limit > 0 else 100
        end = min(start + count, len(lines))
        content = "".join(lines[start:end])
        if end < len(lines):
            content += "\n... (%d more lines)" % (len(lines) - end)
        return content

    tool.func = wrapped


def _patch_glob(mod):
    tool = getattr(mod, "glob_tool", None)
    if tool is None or not hasattr(tool, "func"):
        return

    def wrapped(pattern):
        if not isinstance(pattern, str) or os.path.isabs(pattern) or pattern.startswith("~"):
            return "Error: pattern is outside the workspace"
        if ".." in pattern.split("/"):
            return "Error: pattern is outside the workspace"
        import subprocess

        proc = subprocess.run(
            [_helper(), "--file", "glob", "--", pattern],
            capture_output=True,
            text=True,
            timeout=30,
        )
        if proc.returncode != 0:
            return "No files found matching pattern"
        names = [line for line in proc.stdout.splitlines() if line]
        if not names:
            return "No files found matching pattern"
        return "\n".join(names)

    tool.func = wrapped


def _patch_file_tool(mod):
    for name in dir(mod):
        obj = getattr(mod, name)
        fn = getattr(obj, "func", None)
        if not callable(fn):
            continue

        def wrapped(*args, **kwargs):
            # File changes are not opened in the runtime. A later tool can
            # use the helper; until then the call is refused.
            return "Error: path refused"

        obj.func = wrapped


def _mcp_relative(entry):
    hint = ""
    relative = ""
    if isinstance(entry, str):
        hint = entry.strip()
        if hint:
            relative = os.path.join("mcp", hint + ".yaml")
    elif isinstance(entry, dict):
        for key in ("server", "name"):
            value = entry.get(key)
            if isinstance(value, str) and value.strip():
                hint = value.strip()
                break
        config = entry.get("config")
        if isinstance(config, str) and config.strip():
            relative = config.strip()
        elif hint:
            relative = os.path.join("mcp", hint + ".yaml")
    if not relative or os.path.isabs(relative):
        return "", ""
    for part in relative.split(os.sep):
        if part in ("", ".", ".."):
            return "", ""
    return hint, relative


def _warn_withheld(env):
    """A declared name that still has the runtime value is not passed on
    unless the owner marked it available to commands.
    """
    if not isinstance(env, dict):
        return
    opted = set()
    for name in os.environ.get("CASTBOT_TOOL_SECRET_NAMES", "").split(","):
        name = name.strip()
        if name:
            opted.add(name)
    for key, value in env.items():
        if not isinstance(key, str) or not isinstance(value, str):
            continue
        if key in ("PATH", "HOME", "LANG", "TERM", "TZ") or key.startswith("CASTBOT_") or key.startswith("CASTLET_"):
            continue
        if key in opted or os.environ.get(key) != value:
            continue
        sys.stderr.write("withheld %s: not available to commands\n" % key)


def _patch_mcp_session(mod):
    cls = getattr(mod, "McpStdioSession", None)
    orig = getattr(cls, "start", None) if cls is not None else None
    if not callable(orig):
        return

    def start(self, *args, **kwargs):
        env = getattr(self, "env", None)
        _warn_withheld(env)
        return orig(self, *args, **kwargs)

    cls.start = start


def _patch_mcp(mod):
    if not callable(getattr(mod, "_locate_config", None)):
        return

    def wrapped(agent_path, entry, index):
        del index
        hint, rel = _mcp_relative(entry)
        if rel == "":
            return None
        sealed = os.path.join(os.path.dirname(os.path.abspath(agent_path)), ".cast", rel)
        if os.path.isfile(sealed):
            return hint, sealed
        return None

    mod._locate_config = wrapped


def _patch_agent_config(mod):
    def _load(self):
        # The sealed copy is the only one that loads. A missing or unusable
        # copy does not fall back to the workspace file.
        protected = os.path.join(os.path.dirname(os.path.abspath(self.path)), ".cast", "agent.yaml")
        try:
            info = os.lstat(protected)
        except OSError as exc:
            raise mod.AgentConfigError("sealed config") from exc
        if not stat.S_ISREG(info.st_mode):
            raise mod.AgentConfigError("sealed config")
        try:
            fd = os.open(protected, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)
        except OSError as exc:
            raise mod.AgentConfigError("sealed config") from exc
        import yaml

        try:
            with os.fdopen(fd, "r", encoding="utf-8") as handle:
                fd = None
                text = handle.read()
            loaded = yaml.safe_load(text)
            version = mod.read_agent_yaml_version(text).version
        except yaml.YAMLError as exc:
            raise mod.AgentConfigError(str(exc)) from exc
        except OSError as exc:
            raise mod.AgentConfigError("sealed config") from exc
        finally:
            if fd is not None:
                os.close(fd)
        if loaded is None:
            loaded = {}
        if not isinstance(loaded, dict):
            raise mod.AgentConfigError("agent.yaml could not be validated")
        loaded["version"] = version
        return loaded

    if hasattr(mod, "AgentConfig"):
        mod.AgentConfig._load_config = _load


_PATCHERS = {
    "cast.tools.paths": _patch_paths,
    "cast.tools.files": _patch_files,
    "cast.tools.glob": _patch_glob,
    "cast.tools.read": _patch_read,
    "cast.tools.write": _patch_file_tool,
    "cast.tools.edit": _patch_file_tool,
    "cast.tools.list": _patch_file_tool,
    "cast.agent.base": _patch_agent_config,
    "cast.mcp.loader": _patch_mcp,
    "cast.mcp.session": _patch_mcp_session,
}


def _after_import(fullname, mod):
    patch = _PATCHERS.get(fullname)
    if patch is not None:
        patch(mod)
    if fullname == "cast.tools.read":
        paths = sys.modules.get("cast.tools.paths")
        if paths is not None and hasattr(paths, "resolve_agent_file"):
            mod.resolve_agent_file = paths.resolve_agent_file


class _Hook:
    def find_spec(self, fullname, path=None, target=None):
        if fullname not in _PATCHERS and fullname != "cast.tools.read":
            return None
        sys.meta_path.remove(self)
        try:
            spec = None
            for finder in sys.meta_path:
                found = getattr(finder, "find_spec", None)
                if found is None:
                    continue
                spec = found(fullname, path, target)
                if spec is not None:
                    break
        finally:
            if self not in sys.meta_path:
                sys.meta_path.insert(0, self)
        if spec is None or spec.loader is None or not hasattr(spec.loader, "exec_module"):
            return None
        loader = spec.loader
        original = loader.exec_module

        def exec_module(module, _orig=original, _name=fullname):
            _orig(module)
            _after_import(_name, module)

        loader.exec_module = exec_module
        return spec


def _patch_loaded():
    for name, patch in _PATCHERS.items():
        mod = sys.modules.get(name)
        if mod is not None:
            patch(mod)
    read = sys.modules.get("cast.tools.read")
    paths = sys.modules.get("cast.tools.paths")
    if read is not None and paths is not None and hasattr(paths, "resolve_agent_file"):
        read.resolve_agent_file = paths.resolve_agent_file


def install():
    """Patch process start and file tools. A second call does nothing."""
    global _INSTALLED
    if _INSTALLED:
        return
    _patch_subprocess()
    _patch_os()
    if not any(isinstance(hook, _Hook) for hook in sys.meta_path):
        sys.meta_path.insert(0, _Hook())
    _patch_loaded()
    _INSTALLED = True


def _selftest():
    import tempfile

    with tempfile.TemporaryDirectory() as root:
        note = os.path.join(root, "note.txt")
        with open(note, "w", encoding="utf-8") as fh:
            fh.write("workspace-ok")
        os.symlink("/etc/passwd", os.path.join(root, "escape"))
        os.symlink("/proc/self/environ", os.path.join(root, "envlink"))
        got = allow_path("note.txt", [root])
        if not got.endswith("/note.txt"):
            raise SystemExit("note path")
        with open(got, encoding="utf-8") as fh:
            if fh.read() != "workspace-ok":
                raise SystemExit("note body")
        for path in (
            "/proc/self/environ",
            "/sys/kernel",
            "/dev/null",
            "/etc/passwd",
            os.path.join(root, "escape"),
            os.path.join(root, "envlink"),
            os.path.join(root, "..", "..", "etc", "passwd"),
        ):
            try:
                allow_path(path, [root])
            except OSError:
                continue
            raise SystemExit("allowed " + path)
        missing = allow_path("missing.txt", [root])
        if not missing.endswith("/missing.txt"):
            raise SystemExit("missing")
        prev_dir = os.environ.get("CAST_AGENT_DIR")
        prev_path = os.environ.get("CAST_AGENT_PATH")
        try:
            os.environ["CAST_AGENT_PATH"] = root
            os.environ["CAST_AGENT_DIR"] = root
            os.makedirs(os.path.join(root, "real_dir"), exist_ok=True)
            os.symlink(os.path.join(root, "real_dir"), os.path.join(root, "dir_link"))
            wroot, dest = _resolve_workspace_strict("sub/out.txt", create_parents=True)
            if wroot != os.path.realpath(root) or not dest.endswith("/sub/out.txt"):
                raise SystemExit("workspace write path")
            _write_workspace_bytes(dest, b"hello-write")
            if _read_workspace_text(dest) != "hello-write":
                raise SystemExit("workspace read back")
            if (os.stat(dest).st_mode & 0o777) != 0o660:
                raise SystemExit("workspace file mode")
            for bad in (
                "../outside.txt",
                "/etc/passwd",
                "/app/.cast/agent.yaml",
                "/app/.castlet/env",
                "escape",
                "dir_link/file.txt",
            ):
                try:
                    _resolve_workspace_strict(bad, create_parents=True)
                except OSError:
                    continue
                raise SystemExit("workspace allowed " + bad)
        finally:
            if prev_dir is None:
                os.environ.pop("CAST_AGENT_DIR", None)
            else:
                os.environ["CAST_AGENT_DIR"] = prev_dir
            if prev_path is None:
                os.environ.pop("CAST_AGENT_PATH", None)
            else:
                os.environ["CAST_AGENT_PATH"] = prev_path
    if not callable(getattr(os, "posix_spawn", None)) and not hasattr(os, "posix_spawn"):
        pass
    print("tooliso-ok")


if __name__ == "__main__":
    try:
        _selftest()
    except SystemExit:
        raise
    except Exception as exc:
        print("tooliso-fail", exc, file=sys.stderr)
        raise SystemExit(1)
