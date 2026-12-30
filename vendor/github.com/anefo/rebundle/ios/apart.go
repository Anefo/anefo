package ios

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// apart makes sure that neither place is the other one, or inside of it.
func apart(finished, app string) error {
	for _, places := range [][2]string{{finished, app}, {app, finished}} {
		if in, err := within(places[0], places[1]); err != nil {
			return err
		} else if in {
			return fmt.Errorf("%w: %s and %s", ErrSamePlace, finished, app)
		}
	}
	return nil
}

// within goes up from the place and looks for the folder. It compares the folders
// themselves and not their names, because of links and of disks that ignore upper case.
func within(place, folder string) (bool, error) {
	wanted, err := os.Stat(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look at the app: %w", err)
	}
	place, err = filepath.Abs(place)
	if err != nil {
		return false, fmt.Errorf("find the app: %w", err)
	}
	for isReal := false; ; place = filepath.Dir(place) {
		// The first folder that exists can be a link, and then its parents are elsewhere.
		if !isReal {
			leads, err := filepath.EvalSymlinks(place)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, fmt.Errorf("find the app: %w", err)
			}
			if err == nil {
				place, isReal = leads, true
			}
		}
		if isReal {
			this, err := os.Stat(place)
			if err != nil {
				return false, fmt.Errorf("look at the app: %w", err)
			}
			if os.SameFile(this, wanted) {
				return true, nil
			}
		}
		if place == filepath.Dir(place) {
			return false, nil
		}
	}
}
