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

See [`CHANGELOG.md`](CHANGELOG.md) for the changes in each release.

## Behavior

- `NewDefaultEditor` uses the first of the given environment variables
  (default `EDITOR`) that is set to a non-blank value. If none is, it uses
  `vi`, or `notepad` on Windows. A value with no whitespace, or with
  whitespace but no quotes or backslashes, is split on whitespace and run
  directly. Otherwise, as with `git`, the value is run via `/bin/sh -c`, or
  `cmd /C` on Windows, with the file path quoted for that shell.
- `Launch` saves the terminal state before the editor starts, and restores
  it after the editor exits.
- While the editor runs, `Launch` leaves `SIGINT` and `SIGQUIT` to the
  editor, as `git` does: when they come from the terminal, the editor
  receives them too. A `SIGINT` sent only to your program does not stop the
  editor. `SIGTERM` and `SIGHUP` are forwarded to the editor, and `Launch`
  returns an error reporting the signal, even if the editor exits
  successfully. Either way, `Launch` returns once the editor exits, so your
  cleanup code runs.
- If your program handles `SIGINT` itself, with `signal.Notify`, its
  handler also gets the `SIGINT` that a Ctrl-C in the editor causes: Go
  delivers a signal to every channel notified of it. `IsEditorSignal`
  reports whether a signal your handler received is the editor's, so you
  can leave it to the editor:

  ```go
  for sig := range sigCh {
  	if shelleditor.IsEditorSignal(sig) {
  		continue // A Ctrl-C in the editor: the editor decides.
  	}
  	cancel()
  	return
  }
  ```

  It's right even when your handler gets to the signal after the editor
  has exited, as it can when the Ctrl-C quits the editor. Call it once for
  each signal your handler receives. `Running` reports whether `Launch` is
  running an editor at all.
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
