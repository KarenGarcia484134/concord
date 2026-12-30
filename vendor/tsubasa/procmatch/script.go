// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package procmatch

import (
	"regexp"
	"slices"
	"strings"
)

// takes is what an interpreter does with its options, those of one letter by that: behind which comes what it is to run, as a
// text, and which have something else behind them, the long ones too.
type takes struct{ text, more, long string }

// interpreters run what they are given, and that is what somebody means who speaks of the program.
var interpreters = func() map[string]takes {
	python, node := takes{"c", "WX", ""}, takes{"ep", "rC", "--require --import --loader --experimental-loader --conditions"}
	shell, power := takes{"c", "oO", "--rcfile --init-file"}, takes{"", "", "-executionpolicy -ep -windowstyle -version"}
	return map[string]takes{
		"python": python, "pythonw": python, "pypy": python, "node": node, "nodejs": node, "deno": {"", "c", "--config"}, "bun": {"ep", "rc", ""},
		"sh": shell, "bash": shell, "dash": shell, "ash": shell, "zsh": shell, "ksh": shell, "fish": shell, "pwsh": power, "powershell": power,
		"perl": {"eE", "I", ""}, "ruby": {"e", "IrC", ""}, "php": {"r", "dc", ""}, "lua": {"", "le", ""}, "luajit": {"", "le", ""},
	}
}()

var versioned = regexp.MustCompile(`^([a-z]+)[0-9.]*(\.exe)?$`) // python3.13

func interprets(name string) (does takes, is bool) {
	if of := versioned.FindStringSubmatch(name); of != nil {
		does, is = interpreters[of[1]]
	}
	return does, is
}

// scriptIn is what an interpreter runs, by its name and all that it was started with: the path as it was given, with / and in
// small letters, or a module's name. It is "" for one that runs a text or nothing, and for any other program.
func scriptIn(name string, args []string) string {
	does, is := interprets(name)
	if !is {
		return ""
	}
	next := func(i int) string {
		if i+1 < len(args) {
			return strings.ToLower(strings.ReplaceAll(args[i+1], `\`, "/"))
		}
		return ""
	}
	python, power := strings.HasPrefix(name, "py"), strings.HasPrefix(name, "p") && does.long == interpreters["pwsh"].long
	for i := 0; i+1 < len(args); i++ {
		switch a := next(i); {
		case a == "" || a == "-" || a == "eval" || strings.HasPrefix(a, "--eval") || strings.HasPrefix(a, "--print"):
			return ""
		case a == "run" && does.text != interpreters["node"].text || a == "--": // of deno and bun
		case a[0] != '-':
			if power && !strings.HasSuffix(a, ".ps1") {
				return ""
			}
			return a
		case a == "-file" && power:
			return next(i + 1)
		case slices.Contains(strings.Fields(does.long), a):
			i++
		case a[1] == '-' || power:
		default:
			for at, letter := range args[i+1][1:] {
				if strings.ContainsRune(does.text, letter) {
					return ""
				} else if letter == 'm' && python {
					return next(i + 1)
				} else if strings.ContainsRune(does.more, letter) {
					if at+2 == len(a) { // else it is there with it
						i++
					}
					break
				}
			}
		}
	}
	return ""
}

// called is what a script is known by: the name of its file, and that without its ending.
func called(script string) (names []string) {
	name := baseName(script)
	if name == "" {
		return nil
	}
	if at := strings.LastIndexByte(name, '.'); at > 0 && len(name)-at <= 5 {
		return []string{name, name[:at]}
	}
	return []string{name}
}

// Is says whether p is known by name: that of its file, or for an interpreter that of the script's, with its ending or without.
func (p Process) Is(name string) bool {
	return p.Name == name || slices.Contains(called(p.Script), name)
}

// Itself is what to call p by: an interpreter by what it runs.
func (p Process) Itself() string {
	if names := called(p.Script); len(names) > 0 {
		return names[0]
	}
	return p.Name
}
