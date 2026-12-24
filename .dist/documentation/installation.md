---
created: 2024-02-28T05:00:00.000Z
updated: 2024-02-28T05:00:00.000Z
title: "Installation"
index: 0
---

## Installation

The linux instructions assume you understand your local package manager/host environment and have duckdb, git, podman, gpgme, btrfs-progs and golang toolchain 1.23 (or later) installed.

### ubuntu

Install the latest [release](https://github.com/egdaemon/eg/releases/latest) package.

from [gh](https://cli.github.com):

```bash
d=$(mktemp -d) && gh release download --repo egdaemon/eg --pattern "*_$(dpkg --print-architecture).deb" --dir "$d" && sudo apt-get install "$d"/*.deb
```

from curl:

```bash
d=$(mktemp -d) && curl -fsSL https://api.github.com/repos/egdaemon/eg/releases/latest | jq -r --arg a "$(dpkg --print-architecture)" '.assets[] | select(.name | endswith("_" + $a + ".deb")) | .browser_download_url' | xargs curl -fsSL --output-dir "$d" -O && sudo apt-get install "$d"/*.deb
```

from a PPA:

```bash
add-apt-repository ppa:egdaemon/eg
apt-get install eg
```

### archlinux

Install the latest [release](https://github.com/egdaemon/eg/releases/latest) package.

from [aur](https://cli.github.com):

```bash
yay -S egd
```

from [gh](https://cli.github.com):

```bash
d=$(mktemp -d) && gh release download --repo egdaemon/eg --pattern "egd-v*-$(uname -m).pkg.tar.zst" --dir "$d" && sudo pacman -U "$d"/*.pkg.tar.zst
```

from curl:

```bash
d=$(mktemp -d) && curl -fsSL https://api.github.com/repos/egdaemon/eg/releases/latest | jq -r --arg a "$(uname -m)" '.assets[] | select((.name | startswith("egd-v")) and (.name | endswith("-" + $a + ".pkg.tar.zst"))) | .browser_download_url' | xargs curl -fsSL --output-dir "$d" -O && sudo pacman -U "$d"/*.pkg.tar.zst
```

### macosx (beta)

NOTE: currently macosx support for local workloads is in beta, remote workloads is ready. Apple silicon only.

Install the latest [release](https://github.com/egdaemon/eg/releases/latest) from the [tap](https://github.com/egdaemon/homebrew-tap-bin):

```bash
brew install egdaemon/tap-bin/eg
```

`eg compute local` runs the workload in a linux virtual machine. The first run downloads the machine's image, about 1GB, from the latest release into `~/.cache/eg/egiso.release`, and later runs reuse it until a new release publishes one. A workload with its own `.eg/Containerfile` still runs in [podman](https://podman.io) for now (`podman machine init --now`), since macOS can't build the machine's image from it.

### nixos

NOTE: nixos isn't directly supported at this time, and is community driven.

shell.nix:

```bash
let
  nixpkgs = fetchTarball "https://github.com/NixOS/nixpkgs/tarball/nixos-24.11";
  pkgs = import nixpkgs {};
in
  pkgs.mkShell {
    packages = with pkgs; [go duckdb gpgme btrfs-progs];

    PKG_CONFIG_PATH = pkgs.lib.concatStringsSep ":" ["${pkgs.gpgme.dev}/lib/pkgconfig"];
  }
```

### linux from source

```bash
go install github.com/egdaemon/eg/cmd/...@latest
```
