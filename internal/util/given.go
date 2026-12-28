package util

import (
	"maps"
	"sync"
)

// eachSession: Claude Code gives each of its sessions a new one, for messages on
// this machine. It would hold back the output of whoever goes on in a new session.
const eachSession = "CLAUDE_CODE_MESSAGING_TOKEN"

var given struct {
	sync.Mutex
	values map[string]string // value: the variable that it came with
}

// Give is NoteSecret, and the value is one that the attempts of this process are
// given (runner/given.go).
func Give(name, value string, least int) { giveFrom(name, name, value, least) }

func giveFrom(told, name, value string, least int) {
	NoteSecret(name, value, least)
	known.Lock()
	hidden := known.values[value]
	known.Unlock()
	if !hidden || name == eachSession {
		return
	}
	given.Lock()
	defer given.Unlock()
	if given.values == nil {
		given.values = map[string]string{}
	}
	if _, there := given.values[value]; !there {
		given.values[value] = told
	}
}

// GiveURL is Give for what a url brings: a server can print it as it came or decoded.
func GiveURL(name, value string) {
	Give(name, value, 1)
	Give(name, percentDecoded(value), 1)
}

// Given is a copy of the values, each with its variable.
func Given() map[string]string {
	noteSignIns()
	given.Lock()
	defer given.Unlock()
	return maps.Clone(given.values)
}
