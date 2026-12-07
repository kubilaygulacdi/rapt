# Installing rapt

One line installs the latest release (v0.1.0). You can also [build from source](#build-from-source).

## One-line install

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh
```

Windows, in PowerShell or cmd:

```powershell
powershell -c "irm https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.ps1 | iex"
```

Both download the latest release for your system from GitHub Releases, check it against the release's checksums and put `rapt` in `~/.local/bin` (`%USERPROFILE%\.local\bin` on Windows, where Claude Code's installer puts `claude`). They need no sudo or admin rights.

If the folder isn't on your PATH, `install.sh` prints the line that adds it for your shell, and `install.ps1` adds it to your user PATH. Then open a new terminal and run `rapt version`.

For a given release, set `RAPT_VERSION`: `curl … | RAPT_VERSION=v0.1.0 sh`, or `$env:RAPT_VERSION = 'v0.1.0'` in PowerShell.

At the end, on a terminal, both run `rapt setup`, which walks you through setup one screen per step (`install.sh` reads your keys from `/dev/tty`, so this works under `curl … | sh` too). To leave it out, set `RAPT_NO_SETUP=1` (`curl … | RAPT_NO_SETUP=1 sh`, or `$env:RAPT_NO_SETUP = '1'`), and run `rapt setup` yourself later.

## Build from source

You need Go (the version in `go.mod`) and git. On Linux and macOS:

```sh
git clone https://github.com/kubilaygulacdi/rapt.git && cd rapt
make build
install -m 0755 bin/rapt ~/.local/bin/rapt   # outside the repo, where your agent can't replace it
```

On Windows there is no `make`; in PowerShell:

```powershell
go build -o bin\rapt.exe .\cmd\rapt
New-Item -ItemType Directory -Force "$env:USERPROFILE\.local\bin"
Copy-Item bin\rapt.exe "$env:USERPROFILE\.local\bin\"
```

## Checks

`make check` runs `gofmt`, `go vet` and the tests with the race detector, like CI does. On Windows, run `gofmt -l .` (it must print nothing), `go vet ./...` and `go test ./...`.
