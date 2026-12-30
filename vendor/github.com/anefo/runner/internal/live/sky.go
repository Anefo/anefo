package live

import (
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/anefo/runner/internal/build"
	"github.com/anefo/runner/internal/menu"
	"github.com/anefo/runner/internal/process"
	"github.com/anefo/runner/internal/sky"
)

const (
	skyMoves  = 5   // times a second, which is enough for clouds
	free      = 1.3 // no cloud is left, also none that is still on its way out
	mostClear = 0.9 // while it builds, because nobody knows when it ends

	// How much of the sky can get free in a second, so that no cloud jumps when a part ends.
	whileBuilding = 0.06
	whenReady     = 0.45
)

// openSky takes the place of the logo, which comes back when the clouds go away. Without
// enough room now, there is no sky in this build, because the logo stays then.
func (v *View) openSky() {
	if os.Getenv("NO_COLOR") != "" {
		return
	}
	v.sky = sky.New(menu.Logo())
	if lines, _ := v.lines(); !v.hasRoomForSky(len(lines)) {
		v.sky = nil
	} else if v.screen.Above > 0 {
		v.write(fmt.Sprintf("\x1b[%dA\x1b[J", v.screen.Above))
	}
}

// hasRoomForSky reports whether the picture fits above the other lines. What the build
// says is more important, so nothing is left out for the picture.
func (v *View) hasRoomForSky(lines int) bool {
	const around = 2 // an empty line, and the cursor
	isBusy := slices.ContainsFunc(v.parts, func(one part) bool { return one.state == running })
	if v.end == nil && v.open == nobody && !isBusy {
		lines++ // the next part will show its work, and the sky must not go away then
	}
	return v.sky != nil && v.columns > sky.Columns && v.rows >= sky.Rows+lines+around
}

// drawSky returns what puts the picture on the screen, or nothing without enough room. A
// picture that is there already is only passed, because it is larger than all the rest.
func (v *View) drawSky(lines int) string {
	if !v.hasRoomForSky(lines) {
		v.skyShown = ""
		return ""
	}
	const clearRest = "\x1b[K\n"
	picture := strings.Join(v.sky.Draw(v.weather()), clearRest) + clearRest
	if picture == v.skyShown {
		return fmt.Sprintf("\x1b[%dB", sky.Rows+1)
	}
	v.skyShown = picture
	return picture + clearRest
}

// lastSky is the picture that stays when a build has worked.
func (v *View) lastSky() []string {
	if v.end == nil || v.end.result != nil || !v.hasRoomForSky(2+len(v.parts)) {
		return nil
	}
	return append(v.sky.Draw(sky.Weather{Clear: free}), "")
}

func (v *View) weather() sky.Weather {
	now := v.now()
	passed := now.Sub(v.skyAt).Seconds()
	v.skyAt = now
	weather := sky.Weather{Seconds: math.Floor(now.Sub(v.started).Seconds()*skyMoves) / skyMoves}
	switch {
	case v.end == nil:
		v.clear = max(v.clear, min(v.progress(), v.clear+whileBuilding*passed))
	case v.end.result == nil:
		v.clear = min(free, v.clear+whenReady*passed)
	case !errors.Is(v.end.result, process.ErrStopped):
		since := now.Sub(v.end.at)
		weather.IsStorm = true
		weather.IsFlash = since > 400*time.Millisecond && since < 600*time.Millisecond // only once
	}
	weather.Clear = v.clear
	return weather
}

// progress is how far the build is, for the clouds. It is a guess from the last time, so
// it gets slower and never reaches the end by itself.
func (v *View) progress() float64 {
	var all, done float64
	for i := range v.parts {
		one := &v.parts[i]
		expected := one.LastTime
		if expected == 0 {
			expected = 2 * time.Minute
			if one.ID == build.Packages {
				expected = 20 * time.Second
			}
		}
		all += expected.Seconds()
		switch one.state {
		case worked, failed:
			done += expected.Seconds()
		default:
			done += expected.Seconds() * (1 - math.Exp(-1.5*v.taken(one).Seconds()/expected.Seconds()))
		}
	}
	return mostClear * done / max(1, all)
}
