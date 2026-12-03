#!/usr/bin/env python3
"""Generate the documentation diagrams.

Writes each diagram as draw.io XML to docs/img/<name>.drawio, then exports
it to docs/img/<name>.png with the draw.io desktop app's CLI, which the docs
embed. The .drawio files are kept so a diagram can also be edited by hand in
draw.io; edits made that way are lost the next time this script runs, so
change the diagram here instead.

    python3 hack/diagrams/generate.py            # write XML and export PNGs
    python3 hack/diagrams/generate.py --xml-only # write XML only

The draw.io binary is found on PATH (drawio, draw.io) or at the macOS app
path; set DRAWIO to point elsewhere. `make docs-diagrams` runs this.
"""

import argparse
import os
import shutil
import subprocess
import sys
from pathlib import Path
from xml.sax.saxutils import escape

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "docs" / "img"

# A small palette, so the diagrams read as one set.
OPERATOR = "fillColor=#dae8fc;strokeColor=#6c8ebf;"
FORGE = "fillColor=#d5e8d4;strokeColor=#82b366;"
ANVIL = "fillColor=#fff2cc;strokeColor=#d6b656;"
BACKING = "fillColor=#f5f5f5;strokeColor=#666666;"
CLOUD = "fillColor=#e1d5e7;strokeColor=#9673a6;"
EXTERNAL = "fillColor=#ffffff;strokeColor=#999999;dashed=1;"
CR = "fillColor=#ffe6cc;strokeColor=#d79b00;"

BOX = "rounded=1;whiteSpace=wrap;html=1;arcSize=8;fontSize=13;"
GROUP = ("rounded=1;whiteSpace=wrap;html=1;arcSize=3;verticalAlign=top;"
         "align=left;spacingLeft=10;spacingTop=4;fontStyle=1;fontSize=13;")
EDGE = ("edgeStyle=orthogonalEdgeStyle;rounded=1;html=1;endArrow=block;"
        "endFill=1;fontSize=11;labelBackgroundColor=#ffffff;")
DASHED = EDGE + "dashed=1;"


class Diagram:
    """Collects cells and renders a single-page draw.io file."""

    def __init__(self, name, title):
        self.name = name
        self.title = title
        self.cells = []
        self.next_id = 2

    def _id(self):
        self.next_id += 1
        return f"c{self.next_id}"

    def box(self, label, x, y, w, h, style, parent="1"):
        cid = self._id()
        self.cells.append(
            f'<mxCell id="{cid}" value="{escape(label, {chr(34): "&quot;"})}" '
            f'style="{BOX if "verticalAlign=top" not in style else ""}{style}" '
            f'vertex="1" parent="{parent}">'
            f'<mxGeometry x="{x}" y="{y}" width="{w}" height="{h}" as="geometry"/></mxCell>')
        return cid

    def group(self, label, x, y, w, h, colors):
        return self.box(label, x, y, w, h, GROUP + colors)

    def edge(self, src, dst, label="", style=EDGE, exit=None, entry=None):
        cid = self._id()
        extra = ""
        if exit:
            extra += f"exitX={exit[0]};exitY={exit[1]};exitDx=0;exitDy=0;"
        if entry:
            extra += f"entryX={entry[0]};entryY={entry[1]};entryDx=0;entryDy=0;"
        self.cells.append(
            f'<mxCell id="{cid}" value="{escape(label, {chr(34): "&quot;"})}" '
            f'style="{style}{extra}" edge="1" parent="1" source="{src}" target="{dst}">'
            f'<mxGeometry relative="1" as="geometry"/></mxCell>')
        return cid

    def xml(self):
        body = "\n        ".join(self.cells)
        return f"""<mxfile host="gitea-operator hack/diagrams/generate.py">
  <diagram id="{self.name}" name="{escape(self.title)}">
    <mxGraphModel grid="0" page="0" background="#ffffff" math="0" shadow="0">
      <root>
        <mxCell id="0"/>
        <mxCell id="1" parent="0"/>
        {body}
      </root>
    </mxGraphModel>
  </diagram>
</mxfile>
"""


def architecture():
    d = Diagram("architecture", "How it works")
    # Operator, across the top.
    d.group("gitea-operator-system: the manager Deployment (leader-elected)",
            260, 20, 720, 160, OPERATOR)
    ctrl = d.box("<b>Gitea</b> controller<br>StatefulSet, Services, Ingress or routes,<br>"
                 "certificates, NetworkPolicies, buckets, backups", 280, 60, 320, 90, OPERATOR)
    api = d.box("<b>User, Org, Repo, MigrateRepo, Runner</b><br>controllers", 630, 60, 330, 90,
                OPERATOR)

    # Clients, down the left.
    users = d.box("users, git clients", 20, 220, 200, 45, EXTERNAL)
    ing = d.box("Ingress or Gateway<br>HTTPRoute / TCPRoute", 20, 330, 200, 60, EXTERNAL)

    # The instance's namespace.
    d.group("your namespace", 250, 220, 760, 400, FORGE)
    d.group("Gitea pod (StatefulSet &lt;name&gt;)", 280, 260, 440, 345, FORGE)
    forge = d.box("<b>gitea</b> or <b>forgejo</b><br>HTTP 3000, SSH 2222", 300, 300, 400, 90, FORGE)
    d.box("init containers: prepare data and app.ini,<br>restore a backup, migrate the database",
          300, 410, 400, 70, FORGE)
    anvil = d.box("<b>anvil</b> sidecar, on the forge's database:<br>admin password, Auth login "
                  "sources,<br>Backups; restarts the forge on login-source changes",
                  300, 505, 400, 85, ANVIL)
    pg = d.box("<b>Postgres</b><br>Zalando or CloudNativePG", 780, 330, 200, 60, BACKING)
    vk = d.box("<b>Valkey</b> (optional)<br>cache, sessions, queues", 780, 420, 200, 60, BACKING)
    crs = d.box("Auth, Backup resources", 780, 545, 200, 45, CR)

    # The cloud, on the right.
    cloud = d.box("<b>Object storage</b><br>S3, GCS or Azure<br><br>instance bucket<br>"
                  "backup bucket", 1060, 260, 200, 280, CLOUD)

    d.edge(users, ing)
    d.edge(ing, forge, "HTTPS, SSH", exit=(1, 0.5), entry=(0, 0.667))
    d.edge(ctrl, forge, "creates, configures", exit=(0.55, 1), entry=(0.39, 0))
    d.edge(api, forge, "forge API (admin token)", exit=(0.09, 1), entry=(0.9, 0))
    d.edge(ctrl, cloud, "creates buckets, keys, identities", style=DASHED,
           exit=(0.9, 0), entry=(0.5, 0))
    d.edge(forge, pg, exit=(1, 0.55), entry=(0, 0.5))
    d.edge(forge, vk, exit=(1, 0.85), entry=(0, 0.5))
    d.edge(forge, cloud, "attachments, LFS, packages", exit=(1, 0.15), entry=(0, 0.193))
    d.edge(anvil, cloud, "backups", exit=(1, 0.2), entry=(0, 0.943))
    d.edge(anvil, crs, "watches", style=DASHED, exit=(1, 0.729), entry=(0, 0.5))
    return d


def resources():
    d = Diagram("resources", "How the kinds refer to each other")
    gitea = d.box("<b>Gitea</b><br>instance", 300, 20, 460, 60, CR)
    user = d.box("<b>User</b>", 20, 165, 160, 50, CR)
    org = d.box("<b>Org</b><br>teams", 300, 160, 180, 60, CR)
    auth = d.box("<b>Auth</b><br>OIDC login source", 620, 160, 180, 60, CR)
    backup = d.box("<b>Backup</b>", 880, 165, 140, 50, CR)
    repo = d.box("<b>Repo</b>", 100, 320, 160, 50, CR)
    mig = d.box("<b>MigrateRepo</b>", 310, 320, 160, 50, CR)
    runner = d.box("<b>Runner</b><br>act_runner pods", 540, 315, 180, 60, CR)

    d.edge(user, gitea, "spec.instance", exit=(0.5, 0), entry=(0, 0.5))
    d.edge(org, gitea, "spec.instance", exit=(0.5, 0), entry=(0.196, 1))
    d.edge(auth, gitea, "spec.instance<br>(same namespace)", exit=(0.5, 0), entry=(0.891, 1))
    d.edge(backup, gitea, "spec.instance", exit=(0.5, 0), entry=(1, 0.5))
    d.edge(repo, user, "spec.user", exit=(0.25, 0), entry=(0.75, 1))
    d.edge(repo, org, "spec.org", exit=(0.75, 0), entry=(0.2, 1))
    d.edge(mig, org, "spec.org or spec.user", exit=(0.5, 0), entry=(0.5, 1))
    d.edge(runner, org, "spec.org", exit=(0.5, 0), entry=(0.85, 1))
    d.edge(auth, org, "groupTeamMap<br>fills teams", style=DASHED, exit=(0, 0.5), entry=(1, 0.5))
    d.box("Arrows point at what a resource names. Each waits for what it names to be "
          "Ready, and is reconciled again when it is.",
          20, 410, 760, 30, "text;html=1;align=left;fontColor=#666666;fontSize=12;")
    return d


def backup_restore():
    d = Diagram("backup-restore", "Backup and restore")
    gitea = d.box("<b>Gitea</b><br>spec.backup.schedule", 20, 40, 190, 60, CR)
    op = d.box("operator", 320, 40, 140, 60, OPERATOR)
    backup = d.box("<b>Backup</b><br>Pending → Running →<br>Completed / Failed", 560, 30, 200, 80, CR)
    anvil = d.box("<b>anvil</b> in the forge pod", 560, 180, 200, 60, ANVIL)
    bucket = d.box("<b>backup bucket</b><br>gitea-operator-backup-…<br>Gitea: list, read, write,<br>"
                   "no delete; versioned 30 days", 860, 160, 230, 100, CLOUD)
    d.box("&lt;backup&gt;/<br>&nbsp;database.sql.gz<br>&nbsp;data.tar.gz<br>&nbsp;repos.tar.gz<br>"
          "&nbsp;storage/*.tar.gz<br>&nbsp;manifest.json (last)",
          1120, 150, 190, 120,
          "text;html=1;align=left;verticalAlign=middle;fontFamily=monospace;fontSize=11;")
    d.edge(gitea, op, "on schedule")
    d.edge(op, backup, "creates")
    d.edge(backup, anvil, "picks up", exit=(0.5, 1), entry=(0.5, 0))
    d.edge(anvil, bucket, "writes", exit=(1, 0.5), entry=(0, 0.5))

    newg = d.box("<b>new Gitea</b><br>spec.restore.backup<br>or restore.source", 20, 330, 190, 70, CR)
    init = d.box("<b>restore</b> init container<br>(anvil), before the forge starts",
                 560, 330, 200, 70, ANVIL)
    forge = d.box("the forge migrates the database<br>and starts; Restored = True",
                  560, 460, 200, 60, FORGE)
    d.edge(newg, init, "the operator adds it, and<br>read access to the bucket",
           exit=(1, 0.5), entry=(0, 0.5))
    d.edge(bucket, init, "reads, checks SHA-256s", exit=(0.5, 1), entry=(1, 0.5))
    d.edge(init, forge, exit=(0.5, 1), entry=(0.5, 0))
    return d


DIAGRAMS = [architecture, resources, backup_restore]


def drawio_binary():
    if os.environ.get("DRAWIO"):
        return os.environ["DRAWIO"]
    for name in ("drawio", "draw.io"):
        found = shutil.which(name)
        if found:
            return found
    mac = "/Applications/draw.io.app/Contents/MacOS/draw.io"
    return mac if os.path.exists(mac) else None


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--xml-only", action="store_true", help="don't export PNGs")
    args = parser.parse_args()

    OUT.mkdir(parents=True, exist_ok=True)
    sources = []
    for build in DIAGRAMS:
        d = build()
        path = OUT / f"{d.name}.drawio"
        path.write_text(d.xml())
        sources.append(path)
        print(f"wrote {path.relative_to(ROOT)}")

    if args.xml_only:
        return 0
    binary = drawio_binary()
    if not binary:
        print("draw.io not found; install the desktop app or set DRAWIO", file=sys.stderr)
        return 1
    for src in sources:
        png = src.with_suffix(".png")
        subprocess.run([binary, "--export", "--format", "png", "--scale", "2",
                        "--border", "20", "--output", str(png), str(src)],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        print(f"exported {png.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
