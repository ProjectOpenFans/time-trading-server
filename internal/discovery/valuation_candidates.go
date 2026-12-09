package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"unicode"
)

type ValuationCandidate = struct {
	Bio             string   `json:"bio"`
	City            string   `json:"city"`
	HourlyRateCents *int64   `json:"hourly_rate_cents,omitempty"`
	Tags            []string `json:"tags"`
	UserID          int64    `json:"user_id"`
}

func NormalizeCity(city string) string {
	return strings.TrimSuffix(strings.TrimSpace(city), "市")
}

func requestTerms(text string) []string {
	var terms []string
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		var latin strings.Builder
		var prior rune
		for _, r := range word {
			if unicode.Is(unicode.Han, r) {
				if latin.Len() > 0 {
					terms = append(terms, latin.String())
					latin.Reset()
				}
				if prior != 0 {
					terms = append(terms, string([]rune{prior, r}))
				}
				prior = r
			} else {
				prior = 0
				latin.WriteRune(r)
			}
		}
		if latin.Len() > 0 {
			terms = append(terms, latin.String())
		}
	}
	return terms
}

func ValuationCandidates(ctx context.Context, db *sql.DB, buyerID int64, request string, terms []string, city string) ([]ValuationCandidate, error) {
	if len(terms) == 0 {
		terms = requestTerms(request)
	}
	if len(terms) == 0 {
		return nil, nil
	}
	keywords, err := json.Marshal(terms)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `WITH keywords AS (
  SELECT DISTINCT lower(trim(value)) word FROM json_each(?1) WHERE trim(value)<>''
 ), people AS MATERIALIZED (
  SELECT l.user_id,p.city,l.bio,l.expected_hourly_rate_cents rate,
   (SELECT json_group_array(tag ORDER BY position) FROM listing_tags WHERE user_id=l.user_id) tags
  FROM seller_listings l JOIN profiles p ON p.user_id=l.user_id
  WHERE l.user_id<>?2 AND l.expected_hourly_rate_cents>0 AND (?3='' OR p.city=?3 OR p.city=?3||'市')
 )
 SELECT user_id,city,bio,rate,tags FROM people JOIN keywords ON instr(lower(bio||' '||tags),word)>0
 GROUP BY user_id ORDER BY count(*) DESC,user_id LIMIT 24`, string(keywords), buyerID, NormalizeCity(city))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []ValuationCandidate
	for rows.Next() {
		var c ValuationCandidate
		var tags []byte
		if err := rows.Scan(&c.UserID, &c.City, &c.Bio, &c.HourlyRateCents, &tags); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(tags, &c.Tags); err != nil {
			return nil, err
		}
		found = append(found, c)
	}
	return found, rows.Err()
}
