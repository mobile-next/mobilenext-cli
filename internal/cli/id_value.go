package cli

import "errors"

var errEmptyID = errors.New("the id is empty")

// idValue is --device or --sandbox. An empty one is refused, not read as absent: it is what an
// unset shell variable looks like, and the command would act on something else.
type idValue struct {
	target *string
}

func (v *idValue) Set(id string) error {
	if id == "" {
		return errEmptyID
	}
	*v.target = id
	return nil
}

func (v *idValue) String() string {
	if v.target == nil {
		return ""
	}
	return *v.target
}

func (v *idValue) Type() string { return "id" }
