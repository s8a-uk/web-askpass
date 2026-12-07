// Command askpw runs a command and lets you answer its password prompts from a web page.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/s8a-uk/web-askpass/internal/cloudflare"
	"github.com/s8a-uk/web-askpass/internal/config"
	"github.com/s8a-uk/web-askpass/internal/run"
)

var version = "dev" // set by -ldflags "-X main.version=..."

const usage = `usage:
  askpw run [options] -- command [args...]
  askpw cloudflare up|status|down [options]
  askpw version

Run "askpw run -h" or "askpw cloudflare -h" for the options.
`

func main() {
	// Before anything reads a token or an answer: no core dumps, no reading our memory from other processes.
	unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0)
	log.SetFlags(0)
	log.SetPrefix("askpw: ")
	os.Exit(dispatch(os.Args[1:]))
}

// appVersion is the version set at build time, else the module version of "go install ...@vX.Y.Z",
// without the leading "v" either way.
func appVersion() string {
	if version == "dev" {
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			return strings.TrimPrefix(bi.Main.Version, "v")
		}
	}
	return strings.TrimPrefix(version, "v")
}

func dispatch(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "run":
		cfg, rest, err := config.Load("run", args[1:], os.Environ())
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		if err != nil {
			log.Print(err)
			return 125
		}
		return run.Main(cfg, rest)
	case "cloudflare":
		return cloudflareCmd(args[1:])
	case "version":
		fmt.Println("askpw " + appVersion())
		return 0
	case "-h", "-help", "--help", "help":
		fmt.Print(usage)
		return 0
	}
	fmt.Fprint(os.Stderr, usage)
	return 2
}

// cloudflareCmd exits 0 on success, 1 on failure and 2 on a usage error.
func cloudflareCmd(args []string) int {
	actions := map[string]func(*cloudflare.Client, config.Config) error{
		"up": cloudflare.Up, "status": cloudflare.Status, "down": cloudflare.Down,
	}
	if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		config.Load("cloudflare up", args, os.Environ()) // prints the options (up has them all)
		return 0
	}
	if len(args) == 0 || actions[args[0]] == nil {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	cfg, _, err := config.Load("cloudflare "+args[0], args[1:], os.Environ())
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		log.Print(err)
		return 2
	}
	c, err := cloudflare.NewClient(os.Getenv, appVersion(), os.Stdout)
	if err == nil {
		err = actions[args[0]](c, cfg)
	}
	if err != nil {
		log.Print(err)
		return 1
	}
	return 0
}
