# shelleditor
Invoke the shell `EDITOR` like `kubectl edit` does.

This code is adapted from [kubectl](https://github.com/kubernetes/kubectl/tree/master/pkg/cmd/util/editor).
Thanks lads.

Why not import the `kubectl` code directly? It has tons of dependencies that are not needed
for this simple task.

## Usage

Import via the normal mechanism.

```shell
go get -u github.com/neilotoole/shelleditor
```

`shelleditor` requires Go 1.21 or later.

## Behavior

- `NewDefaultEditor` uses the first of the given environment variables
  (default `EDITOR`) that is set to a non-blank value. If none is, it uses
  `vi`, or `notepad` on Windows. If the value contains quotes or
  backslashes, the editor is run via the user's shell (`$SHELL -c`, or
  `cmd /C` on Windows).
- `Launch` saves the terminal state before the editor starts, and restores
  it after the editor exits.
- While the editor runs, `Launch` leaves `SIGINT` and `SIGQUIT` to the
  editor (as `git` does), and forwards `SIGTERM` and `SIGHUP` to it. Either
  way, `Launch` returns once the editor exits, so your cleanup code runs.
- Errors returned by `Launch` wrap the underlying error, so you can use
  `errors.Is(err, exec.ErrNotFound)`, or `errors.As` with `*exec.ExitError`
  to get the editor's exit code.

## Example program

There's an example program in [`cmd/shelleditor`](https://github.com/neilotoole/shelleditor/blob/master/cmd/shelleditor/main.go).

```shell
$ go install github.com/neilotoole/shelleditor/cmd/shelleditor@latest
$ shelleditor hello.txt
```

It's very simple:

```go
package main

import (
	"fmt"
	"os"

	"github.com/neilotoole/shelleditor"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "Usage: shelleditor PATH")
		os.Exit(1)
	}

	ed := shelleditor.NewDefaultEditor("EDITOR")
	if err := ed.Launch(os.Args[1]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
```

To edit content that isn't in a file yet, use `LaunchTempFile`, which
writes the content to a temporary file, opens it in the editor, and returns
the edited content and the path of the temporary file, which you should
remove when done.

## Alternatives

- [tj/go-editor](https://github.com/tj/go-editor)
