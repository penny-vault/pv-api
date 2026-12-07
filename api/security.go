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
	"fmt"
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/penny-vault/pv-api/openapi"
)

// SecuritySearcher finds securities whose ticker or name matches a query,
// best match first.
type SecuritySearcher interface {
	SearchSecurities(ctx context.Context, query string) ([]openapi.Security, error)
}

// PVDataSecurities searches the assets view of a pv-data database.
type PVDataSecurities struct {
	Pool *pgxpool.Pool
}

// Only active assets are returned because pvbt resolves tickers against active
// assets alone. starts_with and strpos treat % and _ in the query literally.
const searchSecuritiesSQL = `
SELECT ticker, coalesce(name, ''), composite_figi
  FROM assets
 WHERE active
   AND (starts_with(upper(ticker), upper($1)) OR strpos(upper(name), upper($1)) > 0)
 ORDER BY CASE
            WHEN upper(ticker) = upper($1) THEN 0
            WHEN starts_with(upper(ticker), upper($1)) THEN 1
            ELSE 2
          END,
          ticker, composite_figi
 LIMIT 10`

// SearchSecurities implements SecuritySearcher.
func (s PVDataSecurities) SearchSecurities(ctx context.Context, query string) ([]openapi.Security, error) {
	rows, err := s.Pool.Query(ctx, searchSecuritiesSQL, query)
	if err != nil {
		return nil, fmt.Errorf("search securities: %w", err)
	}
	securities, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openapi.Security, error) {
		var security openapi.Security
		err := row.Scan(&security.Ticker, &security.Name, &security.CompositeFigi)
		return security, err
	})
	if err != nil {
		return nil, fmt.Errorf("search securities: %w", err)
	}
	return securities, nil
}

// SecurityNames implements portfolio.SecurityNamer: composite FIGI -> name
// for every FIGI pv-data knows, active or not (a strategy may still hold a
// delisted security).
func (s PVDataSecurities) SecurityNames(ctx context.Context, figis []string) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx,
		`SELECT composite_figi, coalesce(name, '') FROM assets WHERE composite_figi = ANY($1)`, figis)
	if err != nil {
		return nil, fmt.Errorf("security names: %w", err)
	}
	defer rows.Close()

	names := make(map[string]string, len(figis))
	for rows.Next() {
		var figi, name string
		if err := rows.Scan(&figi, &name); err != nil {
			return nil, fmt.Errorf("security names scan: %w", err)
		}
		names[figi] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("security names: %w", err)
	}
	return names, nil
}

// RegisterSecurityRoutes mounts the security search endpoint. A nil searcher
// responds 501.
func RegisterSecurityRoutes(r fiber.Router, searcher SecuritySearcher) {
	r.Get("/security", func(c fiber.Ctx) error {
		if searcher == nil {
			return WriteProblem(c, ErrNotImplemented)
		}
		query := strings.TrimSpace(c.Query("q"))
		if query == "" {
			return c.JSON([]openapi.Security{})
		}
		securities, err := searcher.SearchSecurities(c.Context(), query)
		if err != nil {
			return WriteProblem(c, err)
		}
		return c.JSON(securities)
	})
}
