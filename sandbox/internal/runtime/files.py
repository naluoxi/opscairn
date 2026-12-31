"""Runs unprivileged in the Workspace via execd. The cwd is the volume root."""
import base64
import json
import os
import secrets
import stat
import sys

LIMIT = 2 << 20
DIRECTORY = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_RDONLY


class Invalid(Exception):
    pass


def read_file(parent, name):
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
    with os.fdopen(fd, "rb") as f:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
            raise Invalid("unsafe_file")
        data = f.read(LIMIT + 1)
        if len(data) > LIMIT:
            raise Invalid("file_too_large")
        return data


def write_file(parent, name, data):
    if len(data) > LIMIT:
        raise Invalid("file_too_large")
    mode = 0o600
    try:
        info = os.stat(name, dir_fd=parent, follow_symlinks=False)
        if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
            raise Invalid("unsafe_file")
        mode = info.st_mode & 0o777
    except FileNotFoundError:
        pass
    temp = ".opscairn-" + secrets.token_hex(16)
    fd = os.open(temp, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600, dir_fd=parent)
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
            f.flush()
            os.fchmod(fd, mode)
            os.fsync(fd)
        os.replace(temp, name, src_dir_fd=parent, dst_dir_fd=parent)
    finally:
        try:
            os.unlink(temp, dir_fd=parent)
        except FileNotFoundError:
            pass


def version(info):
    if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
        raise Invalid("unsafe_file")
    return ":".join(map(str, (info.st_dev, info.st_ino, info.st_size,
                             info.st_mtime_ns, info.st_ctime_ns)))


def export_block(parent, name, request):
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
    with os.fdopen(fd, "rb") as f:
        info = os.fstat(fd)
        tag = version(info)
        if info.st_size > request["limit"]:
            raise Invalid("file_too_large")
        offset = request["offset"]
        if offset and tag != request["version"]:
            raise Invalid("file_changed")
        f.seek(offset)
        data = f.read(LIMIT)
        if version(os.fstat(fd)) != tag or len(data) != min(LIMIT, info.st_size - offset):
            raise Invalid("file_changed")
        return {"data": base64.b64encode(data).decode(), "version": tag, "size": info.st_size}


def import_block(parent, name, request, source):
    # Keep partial transfers separate until all bytes arrive. Only the
    # Connector chooses the staging filename.
    temp = ".opscairn-" + request["transfer"]
    if request.get("abort"):
        try:
            os.unlink(temp, dir_fd=parent)
        except FileNotFoundError:
            pass
        return {}
    size = request.get("size", 0)
    offset = request["offset"]
    flags = os.O_WRONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_APPEND
    if not offset:
        flags |= os.O_CREAT | os.O_EXCL
    fd = os.open(temp, flags, 0o600, dir_fd=parent)
    with os.fdopen(fd, "ab") as f:
        info = os.fstat(fd)
        tag = version(info)
        if info.st_size != offset or offset and request["version"] != tag:
            raise Invalid("file_changed")
        data = source.read(LIMIT + 1)
        if len(data) != min(LIMIT, size - offset):
            raise Invalid("file_changed")
        f.write(data)
        f.flush()
        info = os.fstat(fd)
        if info.st_size != offset + len(data):
            raise Invalid("file_changed")
        if info.st_size < size:
            return {"version": version(info)}
        try:
            dest = os.stat(name, dir_fd=parent, follow_symlinks=False)
            version(dest)
            os.fchmod(fd, dest.st_mode & 0o777)
        except FileNotFoundError:
            pass
        os.fsync(fd)
        if version(os.fstat(fd)) != version(os.stat(temp, dir_fd=parent, follow_symlinks=False)):
            raise Invalid("file_changed")
        os.replace(temp, name, src_dir_fd=parent, dst_dir_fd=parent)
        return {"value": {"path": request["path"], "bytes": size}}


def search(root, path, query):
    matches = []

    def scan_file(parent, name, relative):
        text = read_file(parent, name).decode()
        for index, line in enumerate(text.splitlines(), 1):
            if query in line:
                matches.append({"path": relative, "line": index, "text": line[:512]})
                if len(matches) >= 100:
                    return True
        return False

    leaf = os.path.basename(path)
    if leaf in ("", ".."):
        raise Invalid("invalid_path")
    if not stat.S_ISDIR(os.stat(leaf, dir_fd=root, follow_symlinks=False).st_mode):
        truncated = scan_file(root, leaf, path)
        return matches, truncated
    directory = os.open(leaf, DIRECTORY, dir_fd=root)
    visited = 0
    for subdir, dirs, files, parent in os.fwalk(".", dir_fd=directory, follow_symlinks=False):
        dirs[:] = [d for d in dirs if d != ".git"]
        if subdir.count("/") > 32:
            dirs.clear()
        visited += len(files) + len(dirs)
        if visited > 5000:
            return matches, True
        for name in files:
            try:
                relative = os.path.normpath(os.path.join(path, subdir, name))
                if scan_file(parent, name, relative):
                    return matches, True
            except (Invalid, OSError, UnicodeError):
                continue
    return matches, False


def perform(request, source):
    tool = request["tool"].removeprefix("workspace_")
    path = request.get("path", ".")
    info = {"path": path}
    parts = path.split("/")
    directory = tool in ("list", "browse")
    parent = os.open(".", DIRECTORY)
    for part in parts if directory else parts[:-1]:
        if part == ".":
            continue
        if part in ("", ".."):
            raise Invalid("invalid_path")
        if tool == "write_file" or tool == "import" and not request["offset"] and not request.get("abort"):
            try:
                os.mkdir(part, 0o700, dir_fd=parent)
            except FileExistsError:
                pass
        nxt = os.open(part, DIRECTORY, dir_fd=parent)
        os.close(parent)
        parent = nxt
    if tool == "browse":
        import heapq
        # Keyset pagination keeps memory bounded even for large directories.
        after = request.get("after", "")
        with os.scandir(parent) as scan:
            names = heapq.nsmallest(101, (e.name for e in scan if e.name > after))
        entries = []
        for name in names[:100]:
            try:
                meta = os.stat(name, dir_fd=parent, follow_symlinks=False)
            except FileNotFoundError:
                continue
            entries.append({"name": name, "directory": stat.S_ISDIR(meta.st_mode),
                            "file": stat.S_ISREG(meta.st_mode) and meta.st_nlink == 1,
                            "size": meta.st_size, "modified": int(meta.st_mtime)})
        info.update(entries=entries, after=names[99] if len(names) > 100 else "")
    elif tool == "list":
        entries = []
        with os.scandir(parent) as scan:
            for entry in scan:
                if len(entries) == 256:
                    info["truncated"] = True
                    break
                entries.append({"name": entry.name, "directory": entry.is_dir(follow_symlinks=False),
                                "symlink": entry.is_symlink()})
        info["entries"] = sorted(entries, key=lambda e: e["name"])
    elif tool == "search":
        info["matches"], info["truncated"] = search(parent, path, request["query"])
    else:
        name = parts[-1]
        if name in ("", ".", ".."):
            raise Invalid("invalid_path")
        if tool == "export":
            return export_block(parent, name, request)
        if tool == "import":
            return import_block(parent, name, request, source)
        if tool == "read_file":
            lines = read_file(parent, name).decode().splitlines(keepends=True)
            first = request.get("start_line", 1)
            end = request.get("end_line", len(lines))
            text = "".join(lines[first - 1:end])
            info.update(content=text[:65536], truncated=len(text) > 65536, total_lines=len(lines))
        else:
            if tool == "write_file":
                data = request.get("content", "").encode()
            elif tool == "edit_file":
                text = read_file(parent, name).decode()
                old = request["old_text"]
                if text.count(old) != 1:
                    raise Invalid("edit_conflict")
                data = text.replace(old, request.get("new_text", ""), 1).encode()
            else:
                raise Invalid("invalid_request")
            write_file(parent, name, data)
            info["bytes"] = len(data)
    return {"value": info}


try:
    with open(sys.argv[1], "rb") as source:
        response = perform(json.loads(source.readline()), source)
except Invalid as err:
    response = {"error": str(err)}
except FileNotFoundError:
    response = {"error": "not_found"}
except UnicodeError:
    response = {"error": "not_text"}
except OSError as err:
    response = {"error": "disk_limit" if err.errno in (28, 122) else "file_access"}
payload = json.dumps(response, separators=(",", ":"))
for offset in range(0, len(payload), 8192):
    print(payload[offset:offset + 8192])
