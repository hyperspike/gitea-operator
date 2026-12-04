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

Boxes carry vendor icons: Kubernetes, AWS, Google Cloud and Azure ones from
draw.io's built-in shape libraries, and the logos in hack/diagrams/icons/
(which draw.io has no stencil for) embedded as data URIs.
"""

import argparse
import base64
import os
import shutil
import subprocess
import sys
from pathlib import Path
from xml.sax.saxutils import escape

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "docs" / "img"
ICONS = Path(__file__).resolve().parent / "icons"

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


def _logo(name):
    data = base64.b64encode((ICONS / f"{name}.svg").read_bytes()).decode()
    return f"shape=image;imageAspect=1;aspect=fixed;image=data:image/svg+xml,{data};"


def _k8s(icon):
    return ("shape=mxgraph.kubernetes.icon2;aspect=fixed;fillColor=#2875E2;"
            f"strokeColor=#ffffff;prIcon={icon};")


# Icon styles, by what they stand for.
ICON = {
    "gitea": _logo("gitea"),
    "forgejo": _logo("forgejo"),
    "postgres": _logo("postgresql"),
    "valkey": _logo("valkey"),
    "s3": ("shape=mxgraph.aws4.resourceIcon;resIcon=mxgraph.aws4.s3;aspect=fixed;"
           "gradientColor=#60A917;gradientDirection=north;fillColor=#277116;strokeColor=#ffffff;"),
    "gcs": "shape=mxgraph.gcp3.cloud_storage;aspect=fixed;fillColor=#4285f4;strokeColor=none;",
    "azure": "shape=image;aspect=fixed;image=img/lib/azure2/storage/Storage_Accounts.svg;",
    "deploy": _k8s("deploy"),
    "controller": _k8s("c_m"),
    "crd": _k8s("crd"),
    "ns": _k8s("ns"),
    "pod": _k8s("pod"),
    "ingress": _k8s("ing"),
    "user": _k8s("user"),
    "init": _k8s("job"),
}
ICON_GAP = 6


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

    def box(self, label, x, y, w, h, style, icons=(), size=28, place="left"):
        """Adds a box, with icons at its left, centred vertically ("left"),
        across its top ("top"), or at its top-left corner ("corner", for
        groups); the label is padded to clear them."""
        if icons:
            span = len(icons) * size + (len(icons) - 1) * ICON_GAP
            if place == "top":
                style += f"spacingTop={size + 8};"
                ix, iy = x + (w - span) / 2, y + 10
            elif place == "corner":
                style += f"spacingLeft={span + 16};spacingTop=8;"
                ix, iy = x + 8, y + 6
            else:
                style += f"spacingLeft={span + 14};"
                ix, iy = x + 10, y + (h - size) / 2
        cid = self._cell(label, x, y, w, h,
                         (BOX if "verticalAlign=top" not in style else "") + style)
        for i, icon in enumerate(icons):
            self._cell("", ix + i * (size + ICON_GAP), iy, size, size,
                       "html=1;" + ICON[icon])
        return cid

    def _cell(self, label, x, y, w, h, style):
        cid = self._id()
        self.cells.append(
            f'<mxCell id="{cid}" value="{escape(label, {chr(34): "&quot;"})}" '
            f'style="{style}" vertex="1" parent="1">'
            f'<mxGeometry x="{x}" y="{y}" width="{w}" height="{h}" as="geometry"/></mxCell>')
        return cid

    def group(self, label, x, y, w, h, colors, icons=()):
        return self.box(label, x, y, w, h, GROUP + colors, icons, size=26, place="corner")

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
        return f"""<mxfile host="forge-operator hack/diagrams/generate.py">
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
    d.group("forge-operator-system: the manager Deployment (leader-elected)",
            260, 20, 720, 160, OPERATOR, icons=["deploy"])
    ctrl = d.box("<b>Gitea</b> controller<br>StatefulSet, Services, Ingress or routes,<br>"
                 "certificates, NetworkPolicies, buckets, backups", 280, 60, 335, 90, OPERATOR,
                 icons=["controller"])
    api = d.box("<b>User, Org, Repo, MigrateRepo,<br>Runner, OAuthApp</b> controllers", 640, 60, 320, 90,
                OPERATOR, icons=["controller"])

    # Clients, down the left.
    users = d.box("users, git clients", 20, 220, 200, 45, EXTERNAL, icons=["user"])
    ing = d.box("Ingress or Gateway<br>HTTPRoute / TCPRoute", 20, 330, 200, 60, EXTERNAL,
                icons=["ingress"])

    # The instance's namespace.
    d.group("your namespace", 250, 220, 760, 400, FORGE, icons=["ns"])
    d.group("Gitea pod (StatefulSet &lt;name&gt;)", 280, 260, 440, 345, FORGE, icons=["pod"])
    forge = d.box("<b>gitea</b> or <b>forgejo</b><br>HTTP 3000, SSH 2222", 300, 300, 400, 90, FORGE,
                  icons=["gitea", "forgejo"], size=36)
    d.box("init containers: prepare data and app.ini,<br>restore a backup, migrate the database",
          300, 410, 400, 70, FORGE, icons=["init"])
    anvil = d.box("<b>anvil</b> sidecar, on the forge's database:<br>admin password, Auth login "
                  "sources,<br>Backups; restarts the forge on login-source changes",
                  300, 505, 400, 85, ANVIL)
    pg = d.box("<b>Postgres</b><br>Zalando or<br>CloudNativePG", 780, 320, 200, 70, BACKING,
               icons=["postgres"], size=32)
    vk = d.box("<b>Valkey</b> (optional)<br>cache, sessions,<br>queues", 780, 415, 200, 70,
               BACKING, icons=["valkey"], size=32)
    crs = d.box("Auth, Backup resources", 780, 545, 200, 45, CR, icons=["crd"])

    # The cloud, on the right.
    cloud = d.box("<b>Object storage</b><br>S3, GCS or Azure<br><br>instance bucket<br>"
                  "backup bucket", 1060, 260, 200, 280, CLOUD,
                  icons=["s3", "gcs", "azure"], size=40, place="top")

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
    gitea = d.box("<b>Gitea</b><br>instance: Gitea or Forgejo", 300, 20, 460, 60, CR,
                  icons=["crd", "gitea", "forgejo"])
    user = d.box("<b>User</b>", 20, 165, 160, 50, CR, icons=["crd"])
    org = d.box("<b>Org</b><br>teams", 300, 160, 180, 60, CR, icons=["crd"])
    auth = d.box("<b>Auth</b><br>OIDC login source", 620, 160, 180, 60, CR, icons=["crd"])
    backup = d.box("<b>Backup</b>", 880, 165, 140, 50, CR, icons=["crd"])
    repo = d.box("<b>Repo</b>", 100, 320, 160, 50, CR, icons=["crd"])
    mig = d.box("<b>MigrateRepo</b>", 300, 320, 180, 50, CR, icons=["crd"])
    runner = d.box("<b>Runner</b><br>act_runner pods", 540, 315, 180, 60, CR, icons=["crd"])
    oauth = d.box("<b>OAuthApp</b><br>credentials Secret", 20, 20, 200, 60, CR, icons=["crd"])

    d.edge(user, gitea, "spec.instance", exit=(0.5, 0), entry=(0.05, 1))
    d.edge(org, gitea, "spec.instance", exit=(0.5, 0), entry=(0.196, 1))
    d.edge(auth, gitea, "spec.instance<br>(same namespace)", exit=(0.5, 0), entry=(0.891, 1))
    d.edge(backup, gitea, "spec.instance", exit=(0.5, 0), entry=(1, 0.5))
    d.edge(oauth, gitea, "spec.instance", exit=(1, 0.5), entry=(0, 0.5))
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
    gitea = d.box("<b>Gitea</b><br>spec.backup.schedule", 20, 40, 190, 60, CR, icons=["crd"])
    op = d.box("operator", 320, 40, 140, 60, OPERATOR, icons=["deploy"])
    backup = d.box("<b>Backup</b><br>Pending → Running →<br>Completed / Failed", 560, 30, 200, 80, CR,
                    icons=["crd"])
    anvil = d.box("<b>anvil</b> in the<br>forge pod", 560, 180, 200, 60, ANVIL, icons=["pod"])
    bucket = d.box("<b>backup bucket</b><br>forge-operator-backup-…<br>Gitea: list, read, write,<br>"
                   "no delete; versioned 30 days", 860, 130, 230, 150, CLOUD,
                   icons=["s3", "gcs", "azure"], size=32, place="top")
    d.box("&lt;backup&gt;/<br>&nbsp;database.sql.gz<br>&nbsp;data.tar.gz<br>&nbsp;repos.tar.gz<br>"
          "&nbsp;storage/*.tar.gz<br>&nbsp;manifest.json (last)",
          1120, 150, 190, 120,
          "text;html=1;align=left;verticalAlign=middle;fontFamily=monospace;fontSize=11;")
    d.edge(gitea, op, "on schedule")
    d.edge(op, backup, "creates")
    d.edge(backup, anvil, "picks up", exit=(0.5, 1), entry=(0.5, 0))
    d.edge(anvil, bucket, "writes", exit=(1, 0.5), entry=(0, 0.5))

    newg = d.box("<b>new Gitea</b><br>spec.restore.backup<br>or restore.source", 20, 330, 190, 70, CR,
                 icons=["crd"])
    init = d.box("<b>restore</b> init container<br>(anvil), before the<br>forge starts",
                 560, 330, 200, 70, ANVIL, icons=["init"])
    forge = d.box("the forge migrates the<br>database and starts;<br>Restored = True",
                  530, 460, 260, 70, FORGE, icons=["gitea", "forgejo"])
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
