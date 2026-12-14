// aurum: a mode-aware agent harness in a single binary.
//
//	aurum                 interactive REPL (works offline; /connect adds a provider)
//	aurum -p "prompt"     one-shot, non-interactive (-json for machine output)
//	aurum route "text"    print the routing decision (offline, no LLM call)
//	aurum eval [file]     evaluate router calibration & ECE
//	aurum doctor          providers, tools, sandbox, and search backends
package main

import "github.com/bhavik/aurum/internal/app"

func main() {
	app.Main()
}
