package plugin

import (
	"fmt"
	"testing"
)

func TestPythonRegistrationsInEverySpelling(t *testing.T) {
	source := `# @register("auth", "in-a-comment")
NAME = "constant"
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
@property
`
	want := "[{auth plain} {auth module} {auth alias} {auth keyword} {auth many-lines} {auth constant} {check called}]"
	if got := fmt.Sprint(pyRegistrations(source)); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}
