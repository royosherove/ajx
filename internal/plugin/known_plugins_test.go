package plugin

import (
	"fmt"
	"testing"
)

func TestPythonRegistrationsInEverySpelling(t *testing.T) {
	source := `# @register("auth", "in-a-comment")
"""An example:
@register("auth", "in-a-docstring")
"""
from ajx.plugins import register, register as reg
NAME = "constant"
x = 1  # @register("auth", "after-code")
# to do; register("check", "after-a-comment")
MORE = "use; register('check', 'in-more-text')"
enc = codecs.register
enc("check", "of-codecs")
HELP = 'use @register("auth", "in-a-string")'
@cli.command("auth", "another-library")
@deco("harness", "another-library")
@register("auth", "plain")
@plugins.register('auth', 'module')
@reg("auth", "alias")
@register("auth", name="keyword")
@register(
    "auth",
    "many-lines",
)
@register("auth", NAME)
register("check", "called")(Thing)
add = register
add("check", "assigned")(Thing)
import os; register("check", "same-line")(Thing)
for each in ("first", "second"):
    register("runner", each)(Thing)
@property
`
	want := "[{auth plain} {auth module} {auth alias} {auth keyword} {auth many-lines} {auth constant} {check called} {check assigned} {check same-line} {runner first} {runner second}]"
	if got := fmt.Sprint(pyRegistrations(source)); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}
