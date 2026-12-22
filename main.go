// vws — Vaultwarden secrets for local commands: a minimal "bws for
// Vaultwarden". Talks the Bitwarden client API (OAuth2 API key), decrypts
// with the standard Bitwarden key chain, and injects secrets as environment
// variables into child processes.
package main

import (
	"fmt"
	"os"

	"vws/internal/cmds"
	"vws/internal/store"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, cmds.Usage())
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "_expire":
		if len(os.Args) != 3 {
			os.Exit(2)
		}
		err = store.Expire(os.Args[2])
	case "login":
		err = cmds.Login(os.Args[2:])
	case "unlock":
		err = cmds.Unlock(os.Args[2:])
	case "lock":
		err = cmds.Lock()
	case "sync":
		err = cmds.Sync(os.Args[2:])
	case "list":
		err = cmds.List(os.Args[2:])
	case "get":
		err = cmds.Get(os.Args[2:])
	case "run":
		err = cmds.Run(os.Args[2:])
	case "skill":
		err = cmds.Skill(os.Args[2:])
	case "upgrade":
		err = cmds.Upgrade(os.Args[2:])
	case "install":
		err = cmds.Install(os.Args[2:])
	case "logout":
		err = cmds.Logout()
	case "version", "-v", "--version":
		fmt.Println(cmds.Version)
	default:
		fmt.Fprintf(os.Stderr, "vws: unknown command %q\n\n%s", os.Args[1], cmds.Usage())
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "vws:", err)
		os.Exit(1)
	}
}
