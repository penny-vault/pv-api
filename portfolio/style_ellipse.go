// Copyright 2021-2026
// SPDX-License-Identifier: Apache-2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package portfolio

import (
	"math"
	"sort"

	"github.com/penny-vault/pv-api/openapi"
)

const (
	// ellipseContainment is the share of the scored weight a style ellipse
	// holds. Morningstar's Ownership Zone uses the same.
	ellipseContainment = 0.75

	// minEllipseFlatness is the smallest ratio of the variances along the
	// minor and major axes that still counts as an ellipse and not a line.
	minEllipseFlatness = 1e-9

	// ellipseTolerance absorbs rounding when comparing to the boundary.
	ellipseTolerance = 1e-9
)

// stylePoint is a holding on the style box.
type stylePoint struct {
	weight float64
	style  float64
	size   float64
}

// stylePoints places the long securities that have both scores, each weighted
// by the part of it that is scored.
func stylePoints(held []heldSecurity, byFigi map[string]SecurityStyleScores) []stylePoint {
	points := make([]stylePoint, 0, len(held))
	for _, security := range held {
		if security.key.unidentified {
			continue
		}
		scores := byFigi[security.key.figi]
		if scores.Style == nil || scores.Size == nil {
			continue
		}
		weight := security.long * min(scores.Style.Coverage, scores.Size.Coverage)
		if weight > 0 {
			points = append(points, stylePoint{weight: weight, style: scores.Style.Value, size: scores.Size.Value})
		}
	}
	return points
}

// styleEllipse returns the ellipse around center that is shaped by the
// weighted spread of points and is just large enough to hold
// ellipseContainment of their weight. It is nil when the points do not spread
// in two directions.
func styleEllipse(center openapi.StyleBoxPosition, points []stylePoint) *openapi.StyleEllipse {
	if center.StyleScore == nil || center.SizeScore == nil {
		return nil
	}
	var total, styleVariance, sizeVariance, covariance float64
	for _, point := range points {
		style, size := point.style-*center.StyleScore, point.size-*center.SizeScore
		total += point.weight
		styleVariance += point.weight * style * style
		sizeVariance += point.weight * size * size
		covariance += point.weight * style * size
	}
	if total <= 0 {
		return nil
	}
	styleVariance /= total
	sizeVariance /= total
	covariance /= total

	// The axes are the eigenvectors of the covariance matrix.
	middle := (styleVariance + sizeVariance) / 2
	spread := math.Hypot((styleVariance-sizeVariance)/2, covariance)
	major, minor := middle+spread, middle-spread
	if minor <= major*minEllipseFlatness {
		return nil
	}
	angle := math.Atan2(2*covariance, styleVariance-sizeVariance) / 2
	sin, cos := math.Sincos(angle)

	// distances are squared, in units of the spread along each axis.
	distances := make([]float64, len(points))
	order := make([]int, len(points))
	for i, point := range points {
		style, size := point.style-*center.StyleScore, point.size-*center.SizeScore
		along, across := style*cos+size*sin, size*cos-style*sin
		distances[i] = along*along/major + across*across/minor
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return distances[order[i]] < distances[order[j]] })

	boundary, inside := 0.0, 0.0
	for _, i := range order {
		// Holdings on the boundary are inside too, whatever their order.
		if inside >= total*(ellipseContainment-ellipseTolerance) && distances[i] > boundary*(1+ellipseTolerance) {
			break
		}
		boundary = max(boundary, distances[i])
		inside += points[i].weight
	}
	if boundary <= 0 {
		return nil
	}
	return &openapi.StyleEllipse{
		CenterStyle:   *center.StyleScore,
		CenterSize:    *center.SizeScore,
		SemiMajorAxis: math.Sqrt(boundary * major),
		SemiMinorAxis: math.Sqrt(boundary * minor),
		Angle:         axisDegrees(angle),
		Containment:   min(inside/total, 1),
	}
}

// axisDegrees converts the direction of an axis to degrees in (-90, 90]; an
// axis points both ways.
func axisDegrees(radians float64) float64 {
	degrees := radians * 180 / math.Pi
	if degrees <= -90 {
		degrees += 180
	}
	return degrees
}
