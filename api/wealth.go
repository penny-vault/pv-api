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

package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/penny-vault/pv-api/openapi"
)

var (
	errSurveyYear        = errors.New("surveyYear must be a year")
	errWealthPercentiles = errors.New("percentiles must be whole numbers from 1 to 99, separated by commas")
	errWealthRankBody    = errors.New("body must be JSON with a netWorth number and an optional group")
	errNetWorthMissing   = errors.New("netWorth is required")
)

// defaultWealthPercentiles are the percentiles GET /wealth/history returns
// when the request does not say.
var defaultWealthPercentiles = []int{10, 25, 50, 75, 90}

// WealthRow is one row of pv-data's wealth_percentiles view. The group's
// figures repeat on each of its percentiles.
type WealthRow struct {
	SurveyYear       int
	DollarYear       int
	GroupType        string
	GroupName        string
	Families         int
	Households       int64
	MeanNetWorth     int64
	RealMeanNetWorth int64
	Percentile       int
	NetWorth         int64
	RealNetWorth     int64
}

// WealthReader loads household net worth percentiles.
type WealthReader interface {
	// WealthRows returns every row, ordered by survey year, then group, then
	// percentile.
	WealthRows(ctx context.Context) ([]WealthRow, error)
}

// PVDataWealth reads the wealth_percentiles view of a pv-data database.
type PVDataWealth struct {
	Pool *pgxpool.Pool
}

const wealthRowsSQL = `
SELECT survey_year, dollar_year, group_type, group_name, families, households,
       mean_net_worth, real_mean_net_worth, percentile, net_worth, real_net_worth
  FROM wealth_percentiles
 ORDER BY survey_year, group_type, group_name, percentile`

// WealthRows implements WealthReader.
func (w PVDataWealth) WealthRows(ctx context.Context) ([]WealthRow, error) {
	rows, err := w.Pool.Query(ctx, wealthRowsSQL)
	if err != nil {
		return nil, fmt.Errorf("wealth percentiles: %w", err)
	}
	wealthRows, err := pgx.CollectRows(rows, pgx.RowToStructByPos[WealthRow])
	if err != nil {
		return nil, fmt.Errorf("wealth percentiles: %w", err)
	}
	return wealthRows, nil
}

// wealthGroup is a group the API serves and its name in pv-data.
type wealthGroup struct {
	openapi.WealthGroup
	pvdataName string
}

// wealthGroups are the groups served, in display order.
var wealthGroups = []wealthGroup{
	{openapi.WealthGroup{Id: openapi.WealthGroupAll, Type: openapi.WealthGroupTypeAll, Name: "All households"}, "all"},
	{openapi.WealthGroup{Id: openapi.WealthGroupAgeUnder35, Type: openapi.WealthGroupTypeAge, Name: "Under 35"}, "under 35"},
	{openapi.WealthGroup{Id: openapi.WealthGroupAge35To44, Type: openapi.WealthGroupTypeAge, Name: "35-44"}, "35-44"},
	{openapi.WealthGroup{Id: openapi.WealthGroupAge45To54, Type: openapi.WealthGroupTypeAge, Name: "45-54"}, "45-54"},
	{openapi.WealthGroup{Id: openapi.WealthGroupAge55To64, Type: openapi.WealthGroupTypeAge, Name: "55-64"}, "55-64"},
	{openapi.WealthGroup{Id: openapi.WealthGroupAge65To74, Type: openapi.WealthGroupTypeAge, Name: "65-74"}, "65-74"},
	{openapi.WealthGroup{Id: openapi.WealthGroupAge75AndOver, Type: openapi.WealthGroupTypeAge, Name: "75 and over"}, "75 and over"},
	{openapi.WealthGroup{Id: openapi.WealthGroupOccupationManagerialProfessional, Type: openapi.WealthGroupTypeOccupation, Name: "Managerial or professional"}, "managerial or professional"},
	{openapi.WealthGroup{Id: openapi.WealthGroupOccupationTechnicalSalesServices, Type: openapi.WealthGroupTypeOccupation, Name: "Technical, sales or services"}, "technical, sales or services"},
	{openapi.WealthGroup{Id: openapi.WealthGroupOccupationOther, Type: openapi.WealthGroupTypeOccupation, Name: "Other occupation"}, "other occupation"},
	{openapi.WealthGroup{Id: openapi.WealthGroupOccupationNotWorking, Type: openapi.WealthGroupTypeOccupation, Name: "Retired or not working"}, "retired or not working"},
}

func findWealthGroup(id string) (openapi.WealthGroup, bool) {
	for _, group := range wealthGroups {
		if string(group.Id) == id {
			return group.WealthGroup, true
		}
	}
	return openapi.WealthGroup{}, false
}

// wealthSurveys is the whole view, arranged for the endpoints.
type wealthSurveys struct {
	// years are the surveys, oldest first.
	years []int
	// dollarYear is the year whose dollars the real values are in; nil when
	// there are no surveys.
	dollarYear *int
	// byGroup holds each group's surveys, oldest first.
	byGroup map[openapi.WealthGroupId][]openapi.WealthSurveyFigures
}

// arrangeWealth arranges rows, which must be in WealthReader's order. Rows of
// groups not in wealthGroups are left out.
func arrangeWealth(rows []WealthRow) wealthSurveys {
	type pvdataGroup struct{ groupType, name string }
	idOf := make(map[pvdataGroup]openapi.WealthGroupId, len(wealthGroups))
	for _, group := range wealthGroups {
		idOf[pvdataGroup{string(group.Type), group.pvdataName}] = group.Id
	}
	arranged := wealthSurveys{years: []int{}, byGroup: make(map[openapi.WealthGroupId][]openapi.WealthSurveyFigures)}
	for _, row := range rows {
		id, served := idOf[pvdataGroup{row.GroupType, row.GroupName}]
		if !served {
			continue
		}
		if len(arranged.years) == 0 || arranged.years[len(arranged.years)-1] != row.SurveyYear {
			arranged.years = append(arranged.years, row.SurveyYear)
			arranged.dollarYear = &row.DollarYear
		}
		surveys := arranged.byGroup[id]
		if len(surveys) == 0 || surveys[len(surveys)-1].SurveyYear != row.SurveyYear {
			surveys = append(surveys, openapi.WealthSurveyFigures{
				SurveyYear:       row.SurveyYear,
				Families:         row.Families,
				Households:       row.Households,
				MeanNetWorth:     row.MeanNetWorth,
				RealMeanNetWorth: row.RealMeanNetWorth,
			})
			arranged.byGroup[id] = surveys
		}
		survey := &surveys[len(surveys)-1]
		survey.Percentiles = append(survey.Percentiles, openapi.WealthPercentile{
			Percentile: row.Percentile, NetWorth: row.NetWorth, RealNetWorth: row.RealNetWorth,
		})
	}
	return arranged
}

// wealthHandler serves the wealth endpoints from one cached copy of the view.
type wealthHandler struct {
	reader WealthReader
	now    func() time.Time
	cache  *refreshCache[wealthSurveys]
}

// RegisterWealthRoutes mounts GET /wealth/percentiles, GET /wealth/history and
// POST /wealth/rank. A nil reader responds 501.
func RegisterWealthRoutes(r fiber.Router, reader WealthReader, now func() time.Time) {
	handler := wealthHandler{reader: reader, now: now, cache: newRefreshCache[wealthSurveys](now)}
	r.Get("/wealth/percentiles", handler.percentiles)
	r.Get("/wealth/history", handler.history)
	r.Post("/wealth/rank", handler.rank)
}

func (h wealthHandler) surveys(ctx context.Context) (cachedValue[wealthSurveys], error) {
	return h.cache.get(ctx, "", func(ctx context.Context, now time.Time) (cachedValue[wealthSurveys], error) {
		rows, err := h.reader.WealthRows(ctx)
		if err != nil {
			return cachedValue[wealthSurveys]{}, err
		}
		return cachedValue[wealthSurveys]{
			value:   arrangeWealth(rows),
			expires: indicatorCacheExpiry(now, len(rows) == 0),
		}, nil
	})
}

func (h wealthHandler) percentiles(c fiber.Ctx) error {
	if h.reader == nil {
		return WriteProblem(c, ErrNotImplemented)
	}
	var requestedYear *int
	if raw := c.Query("surveyYear"); raw != "" {
		year, err := strconv.Atoi(raw)
		if err != nil {
			return WriteProblemWithDetail(c, ErrInvalidParams, errSurveyYear.Error())
		}
		requestedYear = &year
	}
	cached, err := h.surveys(c.Context())
	if err != nil {
		return WriteProblem(c, err)
	}
	surveys := cached.value
	if requestedYear != nil && !slices.Contains(surveys.years, *requestedYear) {
		return WriteProblemWithDetail(c, ErrNotFound, fmt.Sprintf("no survey in %d", *requestedYear))
	}
	if requestedYear == nil && len(surveys.years) > 0 {
		requestedYear = &surveys.years[len(surveys.years)-1]
	}

	response := openapi.WealthPercentiles{
		SurveyYear:  requestedYear,
		DollarYear:  surveys.dollarYear,
		SurveyYears: surveys.years,
		Groups:      []openapi.WealthGroupPercentiles{},
	}
	for _, group := range wealthGroups {
		for _, survey := range surveys.byGroup[group.Id] {
			if survey.SurveyYear != *requestedYear {
				continue
			}
			response.Groups = append(response.Groups, openapi.WealthGroupPercentiles{
				Id:               group.Id,
				Type:             group.Type,
				Name:             group.Name,
				Families:         survey.Families,
				Households:       survey.Households,
				MeanNetWorth:     survey.MeanNetWorth,
				RealMeanNetWorth: survey.RealMeanNetWorth,
				Percentiles:      survey.Percentiles,
			})
		}
	}
	setCacheUntil(c, cached.expires, h.now())
	return c.JSON(response)
}

func (h wealthHandler) history(c fiber.Ctx) error {
	if h.reader == nil {
		return WriteProblem(c, ErrNotImplemented)
	}
	groupID := c.Query("group", string(openapi.WealthGroupAll))
	group, served := findWealthGroup(groupID)
	if !served {
		return WriteProblemWithDetail(c, ErrNotFound, fmt.Sprintf("no group %q", groupID))
	}
	percentiles, err := parseWealthPercentiles(c.Query("percentiles"))
	if err != nil {
		return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
	}
	cached, err := h.surveys(c.Context())
	if err != nil {
		return WriteProblem(c, err)
	}

	response := openapi.WealthHistory{
		Group:      group,
		DollarYear: cached.value.dollarYear,
		Surveys:    []openapi.WealthSurveyFigures{},
	}
	for _, survey := range cached.value.byGroup[group.Id] {
		// The cached percentiles are shared, so collect into a new slice.
		requested := []openapi.WealthPercentile{}
		for _, percentile := range survey.Percentiles {
			if slices.Contains(percentiles, percentile.Percentile) {
				requested = append(requested, percentile)
			}
		}
		survey.Percentiles = requested
		response.Surveys = append(response.Surveys, survey)
	}
	setCacheUntil(c, cached.expires, h.now())
	return c.JSON(response)
}

func parseWealthPercentiles(raw string) ([]int, error) {
	if raw == "" {
		return defaultWealthPercentiles, nil
	}
	var percentiles []int
	for _, field := range strings.Split(raw, ",") {
		percentile, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || percentile < 1 || percentile > 99 {
			return nil, errWealthPercentiles
		}
		percentiles = append(percentiles, percentile)
	}
	return percentiles, nil
}

func (h wealthHandler) rank(c fiber.Ctx) error {
	if h.reader == nil {
		return WriteProblem(c, ErrNotImplemented)
	}
	netWorth, group, err := parseWealthRankRequest(c.Body())
	if err != nil {
		return WriteProblemWithDetail(c, ErrInvalidParams, err.Error())
	}
	cached, err := h.surveys(c.Context())
	if err != nil {
		return WriteProblem(c, err)
	}

	response := openapi.WealthRank{Group: group}
	if surveys := cached.value.byGroup[group.Id]; len(surveys) > 0 {
		latest := surveys[len(surveys)-1]
		response.SurveyYear = &latest.SurveyYear
		for _, percentile := range latest.Percentiles {
			if netWorth < float64(percentile.NetWorth) {
				response.Next = &percentile
				break
			}
			response.Percentile = &percentile.Percentile
		}
	}
	return c.JSON(response)
}

func parseWealthRankRequest(body []byte) (netWorth float64, group openapi.WealthGroup, err error) {
	// openapi.WealthRankRequest cannot tell a missing netWorth from zero.
	var request struct {
		NetWorth *float64 `json:"netWorth"`
		Group    *string  `json:"group"`
	}
	if err := sonic.Unmarshal(body, &request); err != nil {
		return 0, group, errWealthRankBody
	}
	if request.NetWorth == nil {
		return 0, group, errNetWorthMissing
	}
	groupID := string(openapi.WealthGroupAll)
	if request.Group != nil {
		groupID = *request.Group
	}
	group, served := findWealthGroup(groupID)
	if !served {
		return 0, group, fmt.Errorf("%w: no group %q", ErrInvalidParams, groupID)
	}
	return *request.NetWorth, group, nil
}
