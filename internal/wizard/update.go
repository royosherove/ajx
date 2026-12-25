package wizard

import (
	"errors"

	"charm.land/huh/v2"
)

// UpdateChoice asks once for the scope of an available update.
func UpdateChoice(summary string, x IO) (string, error) {
	choice := "all"
	field := huh.NewSelect[string]().Title("Update AJX").Description(summary).Options(
		huh.NewOption("CLI + skill (recommended)", "all"),
		huh.NewOption("CLI only — keep my current skill", "cli"),
		huh.NewOption("Cancel", "cancel"),
	).Value(&choice)
	if err := x.run(huh.NewForm(huh.NewGroup(field))); errors.Is(err, ErrAborted) {
		return "cancel", nil
	} else if err != nil {
		return "", err
	}
	return choice, nil
}
