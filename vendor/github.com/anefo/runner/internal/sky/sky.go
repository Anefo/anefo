// Package sky draws clouds in front of the logo. They go away while a build runs, because
// Anefo means a sky without clouds.
package sky

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
)

// The size of the picture in characters. Each one has two pixels, one above the other.
const (
	Columns = 64
	Rows    = 14
	height  = 2 * Rows
)

// Weather is what the picture shows.
type Weather struct {
	Clear   float64 // how much of the sky is free, from 0 to 1
	IsStorm bool
	IsFlash bool    // lightning
	Seconds float64 // since the start, moves the clouds and the rain
}

// Sky is the picture. It does not change, so drawing it needs little time.
type Sky struct {
	logo   [height][Columns]bool
	clouds []cloud // with those in front at the end
}

// New puts the logo behind the clouds. Its lines have the letters █, ▀ and ▄.
func New(logo []string) *Sky {
	sky := &Sky{clouds: newClouds()}
	width := 0
	for _, line := range logo {
		width = max(width, len([]rune(line)))
	}
	left, top := (Columns-width)/2, (height-2*len(logo))/2
	for i, line := range logo {
		for column, letter := range []rune(line) {
			sky.setLogo(top+2*i, left+column, letter == '█' || letter == '▀')
			sky.setLogo(top+2*i+1, left+column, letter == '█' || letter == '▄')
		}
	}
	return sky
}

func (s *Sky) setLogo(y, x int, isOn bool) {
	if isOn && y >= 0 && y < height && x >= 0 && x < Columns {
		s.logo[y][x] = true
	}
}

// color is a number in the list of 256 colors. Not every terminal has more.
type color uint8

const (
	white color = 231
	rain  color = 67
)

// The sky from dark to light. Clouds take the light, so a free sky is brighter.
var blues = [...]color{24, 24, 25, 25, 26, 27, 33, 39}

// The colors of a cloud from its shadow to its light.
var (
	cloudTones = [tones]color{102, 248, 252, 255}
	stormTones = [tones]color{234, 235, 237, 239}
	flashTones = [tones]color{240, 246, 251, 255}
)

const (
	stormSky color = 233
	flashSky color = 244
)

type picture [height][Columns]color

// Draw returns the lines of the picture, all with the same width.
func (s *Sky) Draw(weather Weather) []string {
	var pixels picture
	s.drawBehind(&pixels, weather)
	s.drawClouds(&pixels, weather)
	if weather.IsStorm {
		drawRain(&pixels, weather.Seconds)
	}
	return pixels.lines()
}

func (s *Sky) drawBehind(pixels *picture, weather Weather) {
	const bands = 7
	cleared := min(1, max(0, weather.Clear))
	for y := range height {
		depth := math.Round(float64(y)/(height-1)*bands) / bands
		sky := blues[int(math.Round(cleared*4+depth*3))]
		logo := white
		if weather.IsStorm {
			sky, logo = stormSky, stormTones[tones-1]
		}
		if weather.IsFlash {
			sky, logo = flashSky, white
		}
		for x := range Columns {
			pixels[y][x] = sky
			if s.logo[y][x] {
				pixels[y][x] = logo
			}
		}
	}
}

func (s *Sky) drawClouds(pixels *picture, weather Weather) {
	colors := cloudTones
	if weather.IsStorm {
		colors = stormTones
	}
	if weather.IsFlash {
		colors = flashTones
	}
	var covered [height][Columns]bool
	for _, one := range s.clouds {
		left, top := one.place(weather)
		for _, dot := range one.dots {
			x, y := left+dot.x, top+dot.y
			if x < 0 || x >= Columns || y < 0 || y >= height {
				continue
			}
			if dot.isEdge && !covered[y][x] {
				continue // the edge is a shadow on the cloud behind it
			}
			pixels[y][x] = colors[dot.tone]
			covered[y][x] = covered[y][x] || !dot.isEdge
		}
	}
}

// drawRain moves the same drops down again and again.
func drawRain(pixels *picture, seconds float64) {
	const drops, length, perSecond = 26, 3, 22
	random := rand.New(rand.NewPCG(3, 1)) //nolint:gosec // only a picture
	for range drops {
		x, y := random.IntN(Columns+height/2), random.IntN(height)
		y = (y + int(seconds*perSecond)) % height
		for i := range length {
			// The wind moves them to the left.
			if row, column := y+i, x-(y+i)/2; row < height && column >= 0 && column < Columns {
				pixels[row][column] = rain
			}
		}
	}
}

// lines writes two pixels as one letter: the upper half has the color of the text, and
// the lower half the color behind it.
func (p *picture) lines() []string {
	var lines []string
	for row := range Rows {
		var line strings.Builder
		var lastUpper, lastLower color // no pixel has the color 0
		for x := range Columns {
			upper, lower := p[2*row][x], p[2*row+1][x]
			if upper != lastUpper || lower != lastLower {
				_, _ = fmt.Fprintf(&line, "\x1b[38;5;%d;48;5;%dm", upper, lower)
				lastUpper, lastLower = upper, lower
			}
			line.WriteString("▀")
		}
		line.WriteString("\x1b[0m")
		lines = append(lines, line.String())
	}
	return lines
}
