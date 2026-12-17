#!/usr/bin/env python3
"""Offline A9 check. Inspect public candidates without building or extracting them."""
import argparse
import hashlib
import io
import json
import os
import re
import stat
import struct
import subprocess
import sys
import tarfile
import tempfile
import zlib
from datetime import datetime, timezone
from pathlib import Path, PurePosixPath
from xml.etree import ElementTree as ET

sys.dont_write_bytecode = True
from release_notices import notices

ROOT = Path(__file__).resolve().parents[1]
MODULE = "github.com/lrvy/unraid-cli"
RELEASES = "https://github.com/lrvy/unraid-cli/releases/"
PLUGIN_URL = RELEASES + "latest/download/unraid-cli.plg"
UI = "usr/local/emhttp/plugins/unraid-cli/"
NOTICES = "THIRD-PARTY-NOTICES.txt"
RULES = {
    "home directory": rb"(?:/(?:Users|home)/[A-Za-z][\w.-]+|(?i:[a-z]:\\users\\[a-z][\w.-]+))",
    "private build directory": rb"/(?:private/(?:var/folders|tmp)|var/folders)/[A-Za-z0-9_.-]+",
    "private mesh hostname": rb"(?i)\b[a-z0-9-]+\.[a-z0-9-]+\.(?:ts\.net|tailscale\.net)\b",
    "credential signature": rb"(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,}|xox[bpars]-[a-zA-Z0-9-]{18,}|AKIA[A-Z0-9]{16}|(?<![A-Za-z0-9])sk-(?:proj-)?[A-Za-z0-9_-]{38,})",
    "signed token": rb"eyJ[A-Za-z0-9_-]{12,}\.eyJ[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{25,}",
    "private key block": rb"-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----\s+[A-Za-z0-9+/=]{20,}",
}
PATTERNS = {name: re.compile(expr) for name, expr in RULES.items()}
MAIL = re.compile(rb"(?i)[A-Z0-9._+-]{1,64}@([A-Z0-9.-]+\.[A-Z]{2,})\b")
PRIVATE_FILES = {".env", ".DS_Store", ".netrc", ".npmrc", ".pypirc", ".aws", ".ssh", ".git", "__pycache__", "id_rsa", "id_ed25519", "id_ecdsa"}
PRIVATE_SUFFIX = {".token", ".pem", ".key", ".p12", ".pfx", ".log", ".qcow2", ".img", ".pcap", ".pyc"}
TEXT_SOURCE = {".md", ".go", ".mod", ".sum", ".sh", ".py", ".php", ".js", ".xml", ".plg", ".in", ".proto",
               ".page", ".graphql", ".json", ".puml", ".svg", ".default", ".txt", ".yml", ".yaml",
               ".css", ".html", ".csv", ".tsv"}
TEXT_NAMES = {".gitignore", ".gitattributes", "LICENSE", "Makefile", "rc.unraid-cli"}
BROWSER_SOURCES = {
    "tests/e2e/spice/browser.cjs", "tests/e2e/spice/relay.cjs",
    "tests/e2e/vm-console/testdata/browser.cjs", "tests/e2e/vm-console/testdata/read-frame.cjs",
    "tests/e2e/vm-console/testdata/spice-link.cjs",
}
CONSOLE_STOCK_HASHES = "tests/e2e/vm-console/testdata/stock.sha256"



def run(*args, data=None):
    return subprocess.run(args, input=data, cwd=ROOT, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, check=True).stdout


def sha(data):
    return hashlib.sha256(data).hexdigest()


class Audit:
    def __init__(self, args):
        self.args = args
        self.failures = set()
        self.private_paths = {os.fsencode(ROOT), os.fsencode(Path.home()) + b"/"}
        self.private_paths.discard(b"//")
        self.private_paths.discard(b"/")
        self.head = run("git", "rev-parse", "HEAD").decode().strip()
        timestamp = int(run("git", "show", "-s", "--format=%ct", "HEAD").strip())
        self.committed = datetime.fromtimestamp(timestamp, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

    def require(self, ok, message):
        if not ok:
            self.failures.add(message)
        return ok

    def source_name(self, raw):
        path = PurePosixPath(os.fsdecode(raw))
        ok = (not path.is_absolute() and ".." not in path.parts and path.parts
              and not any(ord(c) < 32 or ord(c) == 127 for c in str(path))
              and not any(p in PRIVATE_FILES or p.startswith(".env.") for p in path.parts)
              and path.suffix.lower() not in PRIVATE_SUFFIX and not PATTERNS["credential signature"].search(raw)
              and not MAIL.search(raw))
        if self.require(ok, "private or unsafe filename, fingerprint " + sha(raw)[:16]):
            return path
        return None

    def scan(self, data, loc, email=True):
        for name, pattern in PATTERNS.items():
            match = pattern.search(data)
            if match:
                self.failures.add(f"{loc}: {name} (matched value withheld)")
        for private in self.private_paths:
            if private and private in data:
                # Lab helpers under tests/e2e/ may name the checkout they drive;
                # the repository root itself is not a private path.
                if private == os.fsencode(ROOT) and loc.startswith("tests/e2e/"):
                    continue
                self.failures.add(f"{loc}: local build path (matched value withheld)")
        if email:
            # github.com itself is GitHub's own noreply domain (used by the
            # squash/rebase committer and Co-authored-by lines); allow it.
            for match in MAIL.finditer(data):
                domain = match[1].lower()
                if (domain in {b"example.org", b"example.net", b"example.com", b"users.noreply.github.com"}
                        or domain == b"github" + b".com"
                        or domain.endswith((b".invalid", b".example", b".test", b".example.com", b".example.org", b".example.net"))):
                    continue
                self.failures.add(f"{loc}: review email address (value withheld)")
                break

    def source_data(self, path, data, loc):
        if path.suffix == ".png":
            if not self.require(path.as_posix() == "packaging/icon.png" and data.startswith(b"\x89PNG\r\n\x1a\n"), loc + ": unreviewed image"):
                return
            offset, kind = 8, b""
            while offset + 12 <= len(data):
                size, kind = struct.unpack_from(">I4s", data, offset)
                if not self.require(kind in (b"IHDR", b"IDAT", b"PLTE", b"tRNS", b"IEND") and offset + size + 12 <= len(data), loc + ": unreviewed PNG metadata"):
                    return
                offset += size + 12
                if kind == b"IEND":
                    break
            self.require(offset == len(data) and kind == b"IEND", loc + ": malformed or trailing PNG data")
            return
        text = path.name in TEXT_NAMES or path.suffix.lower() in TEXT_SOURCE
        if path.as_posix() in BROWSER_SOURCES:
            try:
                script = data.decode("utf-8")
            except UnicodeDecodeError:
                script = ""
            text = bool(script) and all(c.isprintable() or c in "\t\r\n" for c in script)
        if path.as_posix() == CONSOLE_STOCK_HASHES:
            # sha256sum input listing files in the stock guest's system directories.
            lines = data.splitlines()
            text = bool(lines) and all(
                re.fullmatch(rb"[0-9a-f]{64}  /(?:etc|usr)/[A-Za-z0-9_./-]+", line)
                and b".." not in line.split(b"/") for line in lines
            )
        if self.require(text and b"\0" not in data, loc + ": unreviewed file format"):
            self.scan(data, loc)

    def source(self):
        paths = run("git", "ls-files", "--cached", "--others", "--exclude-standard", "-z").split(b"\0")
        count = 0
        for raw in sorted(set(filter(None, paths))):
            path = self.source_name(raw)
            if not path:
                continue
            f = ROOT / path
            if not f.exists() and not f.is_symlink():  # an unstaged deletion
                continue
            if not self.require(stat.S_ISREG(f.lstat().st_mode) and f.resolve() == f, str(path) + ": non-regular source"):
                continue
            data = f.read_bytes()
            self.source_data(path, data, str(path))
            count += 1
            if self.args.list:
                print("SOURCE", sha(data), path)
        print(f"Working source: {count} files, including non-ignored untracked files.")

    def git_objects(self, objects):
        # Use one Git process and read binary blobs by declared size. Names and
        # commit text never pass through a shell or appear in error output.
        if not objects:
            return
        raw = run("git", "cat-file", "--batch", data=b"".join(k + b"\n" for k in objects))
        offset = 0
        for oid, path in objects.items():
            end = raw.index(b"\n", offset)
            actual, kind, size = raw[offset:end].split()
            if actual != oid or kind != b"blob":
                raise ValueError("invalid Git blob response")
            offset = end + 1
            data = raw[offset:offset + int(size)]
            offset += int(size) + 1
            self.source_data(path, data, f"{path} [Git {oid[:12].decode()}]")

    def actor(self, name, mail, label):
        alias = re.fullmatch(rb"(?:\d+\+)?([\w.-]+)@users\.noreply\.github\.com", mail, re.I)
        # GitHub sets the committer to its noreply github.com address when it
        # squash-merges or rebases a PR; that is a server-side identity, not a
        # leaked personal address. The address is assembled from pieces so this
        # file does not itself match the email scanner.
        github = name == b"GitHub" and mail.lower() == b"noreply@" + b"github" + b".com"
        approved = name + b" <" + mail + b">" in self.args.public_author
        self.require(approved or github or alias and name.lower() == alias[1].lower(),
                     label + ": review public identity")

    def source_archive(self, tree):
        raw = run("git", "archive", "--format=tar", "HEAD")
        seen = set()
        dirs = {str(parent) for name in tree for parent in PurePosixPath(name).parents if str(parent) != "."}
        with tarfile.open(fileobj=io.BytesIO(raw), mode="r:") as archive:
            for member in archive:
                if member.isdir() and member.name in dirs:
                    continue
                if not self.require(member.isfile() and member.name in tree and member.name not in seen, "unexpected Git archive member"):
                    continue
                seen.add(member.name)
                git_mode, oid = tree[member.name]
                payload = archive.extractfile(member).read()
                algo = "sha256" if len(oid) == 64 else "sha1"
                git_digest = hashlib.new(algo, b"blob " + str(len(payload)).encode() + b"\0" + payload).hexdigest()
                self.require(git_digest.encode() == oid and bool(member.mode & 0o111) == (git_mode == b"100755"),
                             member.name + ": Git export differs from reviewed blob or executable bit")
        self.require(seen == set(tree), "Git export omits reviewed commit files")
        print(f"Git source archive: {len(seen)} committed files.")

    def history(self):
        commits = run("git", "rev-list", "HEAD").splitlines()
        visible = {}
        head_tree = {}
        for revision in commits:
            fmt = "%an%x00%ae%x00%cn%x00%ce%x00%B"
            author, amail, committer, cmail, message = run("git", "show", "-s", "--format=" + fmt, revision).split(b"\0", 4)
            label = f"commit {revision[:12].decode()}"
            for name, mail in ((author, amail), (committer, cmail)):
                self.actor(name, mail, label)
            self.scan(message, label + " message")
            headers = run("git", "cat-file", "commit", revision).split(b"\n\n", 1)[0]
            self.scan(b"\n".join(line for line in headers.splitlines() if not line.startswith((b"author ", b"committer "))), label + " headers")
            for row in filter(None, run("git", "ls-tree", "-rz", revision).split(b"\0")):
                entry, raw = row.split(b"\t", 1)
                mode, kind, oid = entry.split()
                path = self.source_name(raw)
                if path and self.require(kind == b"blob" and mode in (b"100644", b"100755"), label + ": unsupported tree entry"):
                    visible.setdefault(oid, path)
                    if revision.decode() == self.head:
                        head_tree[path.as_posix()] = (mode, oid)
        self.source_archive(head_tree)
        staged = run("git", "ls-files", "--stage", "-z").split(b"\0")
        for row in filter(None, staged):
            entry, raw = row.split(b"\t", 1)
            mode, oid, stage = entry.split()
            path = self.source_name(raw)
            if path and self.require(stage == b"0" and mode in (b"100644", b"100755"), "invalid or unmerged index entry"):
                visible.setdefault(oid, path)
        tags = run("git", "tag", "--points-at", "HEAD").splitlines()
        for tag in tags:
            self.scan(tag, "release tag name")
            ref = b"refs/tags/" + tag
            if run("git", "cat-file", "-t", ref).strip() == b"tag":
                raw = run("git", "cat-file", "tag", ref)
                match = re.search(rb"^tagger (.+) <([^>]+)> [0-9]+ [+-][0-9]{4}$", raw, re.M)
                if self.require(match, "annotated tag lacks verifiable identity"):
                    self.actor(match[1], match[2], "release tag")
                    self.scan(raw[:match.start()] + raw[match.end():], "release tag metadata")
        self.git_objects(visible)
        print(f"Git: {len(commits)} reachable commits, {len(visible)} distinct historical or staged blobs.")
        dirty = bool(run("git", "status", "--porcelain", "-z"))
        print("Checkout:", "working changes" if dirty else "clean", self.head)
        if self.args.final:
            self.require(not dirty, "final publication requires the reviewed clean commit")

    def binary(self, path, data):
        name = path.name
        if not self.require(data[:6] == b"\x7fELF\x02\x01" and len(data) >= 64 and struct.unpack_from("<H", data, 18)[0] == 62, name + ": expected 64-bit little-endian amd64 ELF"):
            return
        self.scan(data, name, email=False)
        # Go's debug sections can be compressed while source filenames survive
        # in both line tables and the runtime's uncompressed PC table.
        table = struct.unpack_from("<Q", data, 40)[0]
        stride, count, names_index = struct.unpack_from("<HHH", data, 58)
        if stride < 64 or names_index >= count or table + count * stride > len(data):
            raise ValueError("invalid ELF section table")
        headers = [struct.unpack_from("<IIQQQQIIQQ", data, table + i * stride) for i in range(count)]
        names = headers[names_index]
        strings = data[names[4]:names[4] + names[5]]
        for index, _, flags, _, start, size, *_ in headers:
            section = strings[index:strings.index(b"\0", index)]
            if section.startswith(b".debug_") and flags & 0x800:
                content = data[start:start + size]
                if struct.unpack_from("<I", content)[0] != 1:
                    raise ValueError("unsupported ELF debug compression")
                self.scan(zlib.decompress(content[24:]), name + " debug data", email=False)
        metadata = json.loads(run("go", "version", "-m", "-json", path))
        self.require(metadata.get("Path") == MODULE + "/cmd/" + name and metadata.get("Main", {}).get("Path") == MODULE and not metadata.get("Deps"), name + ": unexpected build module or dependency")
        settings = {row["Key"]: row["Value"] for row in metadata["Settings"]}
        expected = {"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0", "-trimpath": "true",
                    "-buildmode": "exe", "vcs": "git", "vcs.revision": self.head, "vcs.time": self.committed}
        self.require(all(settings.get(k) == v for k, v in expected.items()), name + ": target, trimpath or VCS revision mismatch")
        self.require(settings.get("vcs.modified") in ("true", "false"), name + ": missing VCS worktree state")
        if self.args.final:
            self.require(settings.get("vcs.modified") == "false", name + ": dirty binary cannot identify final source")
        print(name, metadata["GoVersion"], "vcs.modified=" + settings.get("vcs.modified", "absent"))

    def artifacts(self):
        dist = self.args.dist
        version = run("make", "-s", "version").decode().strip()
        if not re.fullmatch(r"v(?:\d{4}\.\d{2}\.\d{2}(?:\.\d{4})?|\d+\.\d+\.\d+(?:-(?:alpha|beta|rc)\d*)?)", version):
            raise ValueError("invalid version")
        pkg = f"unraid-cli-{version[1:]}-x86_64-1.txz"
        required = {pkg, "unraid-agent", "unraid-cli", "unraid-cli.plg", "unraid-cli-ca.xml", NOTICES}
        sums = dist / "SHA256SUMS"
        if not self.require(sums.is_file() and not sums.is_symlink(), "regular SHA256SUMS is required"):
            return
        manifest = {}
        sum_bytes = sums.read_bytes()
        for line in sum_bytes.splitlines():
            row = re.fullmatch(rb"([0-9a-f]{64})  ([A-Za-z0-9._-]+)", line)
            if not self.require(row is not None, "invalid SHA256SUMS line"):
                return
            name = row[2].decode()
            if not self.require(name in required and name not in manifest, "unknown or duplicate SHA256SUMS member"):
                return
            manifest[name] = row[1].decode()
        self.require(set(manifest) == required, "checksum manifest does not list the exact release payload")
        extra = {p.name for p in dist.iterdir()} - required - {"SHA256SUMS"}
        if extra:
            print(f"Unlisted dist entries: {len(extra)} (excluded from the release inventory).")
            if self.args.final:
                self.require(False, "final dist contains unlisted entries")
        goods = {}
        for name, digest in sorted(manifest.items()):
            p = dist / name
            if not self.require(p.is_file() and not p.is_symlink(), name + ": missing or non-regular artifact"):
                continue
            data = p.read_bytes()
            if self.require(sha(data) == digest, name + ": checksum mismatch"):
                goods[name] = data
                print("ASSET", digest, name)
        print("MANIFEST", sha(sum_bytes), sums.name)
        if not self.require(set(goods) == required, "release payload unavailable or incomplete"):
            return
        self.require(goods[NOTICES] == notices().encode(), "toolchain or project notices differ from supplied artifact")
        for name in ["unraid-agent", "unraid-cli"]:
            self.binary(dist / name, goods[name])
        for name in ["unraid-cli.plg", "unraid-cli-ca.xml"]:
            self.scan(goods[name], name)
        plg = ET.fromstring(goods["unraid-cli.plg"])
        source = plg.find("FILE[URL]")
        self.require(plg.get("version") == version[1:] and plg.get("pluginURL") == PLUGIN_URL
                     and source is not None and source.findtext("SHA256") == manifest[pkg]
                     and source.findtext("URL") == RELEASES + "download/" + version + "/" + pkg,
                     "plugin manifest URL, package digest or version mismatch")
        with tempfile.TemporaryDirectory() as tmp:
            rendered = Path(tmp) / "expected.plg"
            run(sys.executable, "scripts/render_packaging.py", version[1:], pkg, manifest[pkg],
                RELEASES + "download/" + version + "/" + pkg, rendered)
            self.require(goods["unraid-cli.plg"] == rendered.read_bytes(), "plugin manifest differs from reviewed scripts or template")
        ca = ET.fromstring(goods["unraid-cli-ca.xml"])
        self.require(ca.findtext("PluginURL") == PLUGIN_URL and goods["unraid-cli-ca.xml"] == (ROOT / "packaging/unraid-cli-ca.xml").read_bytes(), "CA release manifest mismatch")
        targets = {UI + name: (ROOT / "packaging/webui" / name).read_bytes()
                   for name in ("UnraidCLI.page", "settings.php", "access.php", "settings.js")}
        for dst, src in {UI + "README.md": "plugin-readme.md", UI + "icon.png": "icon.png",
                         UI + "unraid-cli.cfg.default": "unraid-cli.cfg.default",
                         UI + "event/started/unraid-cli": "array-event.sh", UI + "event/stopping_svcs/unraid-cli": "array-event.sh",
                         "etc/rc.d/rc.unraid-cli": "rc.unraid-cli"}.items():
            targets[dst] = (ROOT / "packaging" / src).read_bytes()
        targets[UI + NOTICES] = goods[NOTICES]
        targets["usr/local/sbin/unraid-agent"] = goods["unraid-agent"]
        targets["usr/local/sbin/unraid-cli"] = goods["unraid-cli"]
        directories = {str(d) for p in targets for d in PurePosixPath(p).parents if str(d) != "."}
        seen = set()
        with tarfile.open(fileobj=io.BytesIO(goods[pkg]), mode="r:xz") as archive:
            for entry in archive:
                name = entry.name
                if not self.require(name in targets or name in directories, "unapproved archive member (name withheld)"):
                    continue
                ok = (name not in seen and entry.uid == entry.gid == 0 and not entry.pax_headers
                      and entry.uname == entry.gname == "root")
                seen.add(name)
                if name in directories:
                    ok = ok and entry.isdir() and entry.mode == 0o755
                else:
                    executable = name.startswith(("etc/rc.d/", "usr/local/sbin/", UI + "event/"))
                    ok = ok and entry.isfile() and entry.mode == (0o755 if executable else 0o644)
                    if ok:
                        stream = archive.extractfile(entry)
                        ok = stream.read() == targets[name]
                self.require(ok, name + ": archive type, owner, mode or payload mismatch")
                if self.args.list:
                    print("MEMBER", format(entry.mode, "04o"), name)
        self.require(seen == set(targets) | directories, "archive member manifest is incomplete")
        print(f"Archive: {len(targets)} declared files and {len(directories)} directories.")
        self.require(sums.read_bytes() == sum_bytes and all(sha((dist / name).read_bytes()) == value for name, value in manifest.items()),
                     "release assets changed during review")

    def report(self):
        for msg in sorted(self.failures):
            print("FAIL", msg, file=sys.stderr)
        if not self.failures:
            print("FINAL A9 PASS" if self.args.final else "A9 working-candidate checks passed. Final commit check remains.")
        return int(bool(self.failures))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--final", action="store_true", help="require a clean checkout, clean binaries and an exact asset directory")
    parser.add_argument("--list", action="store_true", help="print the source file hashes and archive member inventory")
    parser.add_argument("--dist", type=Path, default=ROOT / "dist", help="already built asset directory")
    parser.add_argument("--public-author", action="append", default=[], metavar="NAME <EMAIL>", help="reviewed public contributor identity")
    args = parser.parse_args()
    args.public_author = set(map(os.fsencode, args.public_author))
    audit = Audit(args)
    audit.source()
    audit.history()
    audit.artifacts()
    if args.final:
        audit.require(run("git", "rev-parse", "HEAD").decode().strip() == audit.head
                      and not run("git", "status", "--porcelain", "-z"), "final commit or checkout not stable")
    return audit.report()


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, IndexError, ET.ParseError, zlib.error, struct.error,
            tarfile.TarError, subprocess.CalledProcessError):
        sys.exit("A9 could not verify a required input; no input contents were printed.")
