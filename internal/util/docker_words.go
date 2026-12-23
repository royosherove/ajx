package util

import (
	"regexp"
	"strings"
)

var dockerTrouble = regexp.MustCompile(`(?m)^(?:time="[^"]*" level=error msg=")?(?:Error response from daemon|error during connect|` +
	`Cannot connect to the Docker daemon|error waiting for|unexpected EOF|OCI runtime exec failed|(?:read|write) unix ).*$`)

// DockerClientWords are the lines of an error output that the docker client
// itself writes when a container or a command did not end by its own, in one
// line; "" when there are none. Nothing of what the program wrote is in it.
func DockerClientWords(stderr string) string {
	return OneLine(strings.Join(dockerTrouble.FindAllString(stderr, -1), " "), 600)
}
