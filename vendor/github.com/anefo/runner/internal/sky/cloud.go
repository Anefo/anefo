package sky

import (
	"math"
	"math/rand/v2"
)

const tones = 4

// cloud is made of circles, with a flat bottom.
type cloud struct {
	x, y   float64
	leaves float64 // how free the sky is when it begins to go
	phase  float64 // so that they do not all move together
	dots   []dot
}

// dot is one pixel, counted from the middle of the cloud.
type dot struct {
	x, y   int
	tone   int
	isEdge bool // above the cloud, to tell it from the one behind it
}

// newClouds covers the whole sky. They are the same in every build.
func newClouds() []cloud {
	random := rand.New(rand.NewPCG(8, 2)) //nolint:gosec // only a picture
	between := func(low, high float64) float64 { return low + random.Float64()*(high-low) }

	var clouds []cloud
	rows := []struct{ y, size float64 }{{2, 9}, {8, 10}, {14, 10}, {20, 11}, {26, 11}, {32, 12}}
	for i, row := range rows {
		for k := range 6 {
			clouds = append(clouds, cloud{
				x:     float64(-6+15*k+7*(i%2)) + between(-2, 2),
				y:     row.y + between(-1.5, 1.5),
				phase: random.Float64() * 6,
				dots:  newDots(row.size*between(0.85, 1.1), between),
			})
		}
	}
	const first, last = 0.02, 0.8
	for i, k := range random.Perm(len(clouds)) {
		// Many leave early, because there is another cloud behind most of them.
		clouds[k].leaves = first + (last-first)*math.Pow(float64(i)/float64(len(clouds)-1), 1.6)
	}
	return clouds
}

type circle struct{ x, y, radius float64 }

func newCircles(size float64, between func(low, high float64) float64) []circle {
	var circles []circle
	width := size * 2.6
	for k := range 5 { // the top
		at := float64(k) / 4
		circles = append(circles, circle{(at - 0.5) * width * 0.62, -size*(0.35+0.4*math.Sin(math.Pi*at)) + between(-1, 0.6), size * between(0.34, 0.5)})
	}
	for k := range 7 { // the wide bottom
		at := float64(k) / 6
		circles = append(circles, circle{(at - 0.5) * width, -size*0.08 + between(-0.8, 0.6), size * (0.24 + 0.22*math.Sin(math.Pi*at)) * between(0.85, 1.15)})
	}
	return circles
}

// newDots paints the cloud with light from the upper left.
func newDots(size float64, between func(low, high float64) float64) []dot {
	circles := newCircles(size, between)
	reach := int(size * 2.2)
	body := map[[2]int]bool{}
	var dots []dot
	for y := -reach; y <= int(size*0.2); y++ {
		for x := -reach; x <= reach; x++ {
			light, isInside := 0.0, false
			for _, one := range circles {
				dx, dy := float64(x)-one.x, float64(y)-one.y
				if dx*dx+dy*dy < one.radius*one.radius {
					light, isInside = (-dy*0.85-dx*0.4)/one.radius, true
				}
			}
			if !isInside {
				continue
			}
			body[[2]int{x, y}] = true
			depth := (float64(y) + size*0.9) / (size * 1.3)
			dots = append(dots, dot{x: x, y: y, tone: toneOf(light*0.55 - depth*0.95 + 0.62)})
		}
	}
	return append(edges(dots, body), dots...)
}

func toneOf(light float64) int {
	tone := 0
	for _, limit := range [tones - 1]float64{-0.38, 0, 0.42} {
		if light > limit {
			tone++
		}
	}
	return tone
}

// edges returns two rows of shadow above the cloud, the darker one next to it.
func edges(dots []dot, body map[[2]int]bool) []dot {
	var found []dot
	for up := 2; up >= 1; up-- {
		for _, one := range dots {
			if above := [2]int{one.x, one.y - up}; !body[above] {
				found = append(found, dot{x: above[0], y: above[1], tone: up, isEdge: true})
			}
		}
	}
	return found
}

// place returns where the middle of the cloud is now. It leaves to the nearer side, first
// slowly and then faster.
func (c cloud) place(weather Weather) (x, y int) {
	gone := max(0, weather.Clear-c.leaves) / 0.2
	away := gone*gone*46 + gone*6
	if c.x < Columns/2 {
		away = -away
	}
	x = int(math.Round(c.x + away + math.Sin(weather.Seconds*0.7+c.phase)*1.6))
	y = int(math.Round(c.y + math.Sin(weather.Seconds*0.5+c.phase*1.5)*0.6))
	return x, y
}
