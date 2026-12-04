package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
)

func seedSmartTemperature(t *testing.T, db *sql.DB, host idgen.ID, end time.Time) (string, string) {
	t.Helper()
	const agent = "temperature-test-agent"
	nvme, sata := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if _, err := db.Exec(`UPDATE hosts SET smart_enabled=TRUE WHERE id=$1`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agents(id,host_id,credential_hash,last_seen_at) VALUES($1,$2,'unused',$3)`, agent, host, end); err != nil {
		t.Fatal(err)
	}
	// Store synthetic observations with the production schema, including two
	// explicit gaps. One is between adjacent observations in the same bucket,
	// with unchanged source and valid expiry, so only the gap can split them.
	_, err := db.Exec(`WITH data AS (
  SELECT n+10000 AS id,$3::text AS device,'NVMe' AS protocol,'temperature' AS family,
    $5::timestamptz-interval '23 hours'+n*interval '30 seconds' AS at,
    CASE n WHEN 275 THEN '93.50' WHEN 575 THEN '-4.25' ELSE (30+n%7)::text END AS value
  FROM generate_series(0,2639) AS n WHERE n NOT BETWEEN 1000 AND 1239
  UNION ALL
  SELECT n+20000,$3,'NVMe','full',$5::timestamptz-interval '23 hours'+n*interval '30 seconds',NULL
  FROM generate_series(0,2630,40) AS n
  UNION ALL
  SELECT n+30000,$3,'NVMe','temperature_gap',$5::timestamptz-interval '23 hours'+n*interval '30 seconds'+interval '15 seconds',NULL
  FROM (VALUES (399),(999)) AS gaps(n)
  UNION ALL
  SELECT n+40000,$4::text,'ATA','temperature',$5::timestamptz-interval '23 hours'+n*interval '10 minutes',(24+n%3)::text
  FROM generate_series(0,131) AS n
  UNION ALL
  SELECT 50000,$4,'ATA','full',$5::timestamptz-interval '23 hours',NULL
)
INSERT INTO disk_health_samples(id,host_id,agent_id,device_id,policy_revision,family,observed_at,received_at,expires_at,disk)
SELECT id,$1,$2,device,1,family,at,at,at+interval '20 minutes',
  jsonb_build_object('agent_id',$2::text,'device_id',device,'protocol',protocol,'family',family,'at',at,
    'expires_at',at+interval '20 minutes','identity_quality','serial','policy_revision','1',
    'sampling_version','synthetic','continuity','1','health','healthy','self_test','{}'::jsonb,
    'metrics',CASE WHEN value IS NULL THEN '{}'::jsonb ELSE
      jsonb_build_object('temperature',jsonb_build_object('value',value,'status','ok','unit','celsius')) END)
FROM data`, host, agent, nvme, sata, end)
	if err != nil {
		t.Fatal(err)
	}
	return nvme, sata
}

func TestSmartTemperatureHistoryWindowAndAuthorization(t *testing.T) {
	f, _, host, _ := newRDPFixture(t)
	ctx := context.Background()
	admin, _, err := f.auth.CreateUserWithRole(ctx, "temperature-admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	member, password, err := f.auth.CreateUser(ctx, "temperature-member")
	if err != nil {
		t.Fatal(err)
	}
	cookie := f.login(t, member.Username, password, 200)
	end := time.Now().UTC().Truncate(time.Second)
	nvme, sata := seedSmartTemperature(t, f.db, host, end)
	start := end.Add(-24 * time.Hour)
	route := func(device string, from, to time.Time) string {
		params := url.Values{"start": {from.Format(time.RFC3339)}, "end": {to.Format(time.RFC3339)}}
		return fmt.Sprintf("/api/hosts/%d/smart/%s/temperature?%s", host, device, params.Encode())
	}
	dense := route(nvme, start, end)
	f.request(t, "GET", dense, nil, nil, "", 401)
	f.request(t, "GET", dense, nil, cookie, "", 403)
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, true); err != nil {
		t.Fatal(err)
	}
	series := func(path string) []inventory.SmartTemperaturePoint {
		response, body := f.request(t, "GET", path, nil, cookie, "", 200)
		if response.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatal("temperature was cacheable")
		}
		var result struct {
			Points []inventory.SmartTemperaturePoint `json:"points"`
		}
		if err := json.Unmarshal(body, &result); err != nil || result.Points == nil {
			t.Fatalf("expected a points array: %v", err)
		}
		return result.Points
	}
	points := series(dense)
	firstAt := end.Add(-23 * time.Hour)
	if len(points) == 0 || len(points) > 600 || !points[0].At.Equal(firstAt) ||
		!points[len(points)-1].At.Equal(firstAt.Add(2639*30*time.Second)) {
		t.Fatalf("dense series lost its bounds or exceeded its budget: %d points", len(points))
	}
	var havePeak, haveLow bool
	breaks := 0
	for i, point := range points {
		havePeak = havePeak || (point.Value == 93.5 && point.At.Equal(firstAt.Add(275*30*time.Second)))
		haveLow = haveLow || (point.Value == -4.25 && point.At.Equal(firstAt.Add(575*30*time.Second)))
		if point.BreakBefore {
			breaks++
		}
		if i > 0 && !point.At.After(points[i-1].At) {
			t.Fatal("temperature samples not strictly ordered")
		}
	}
	if !havePeak || !haveLow || breaks != 3 {
		t.Fatalf("peak=%t low=%t segments=%d", havePeak, haveLow, breaks)
	}
	if sparse := series(route(sata, start, end)); len(sparse) != 132 || !sparse[0].At.Equal(firstAt) ||
		!sparse[131].At.Equal(firstAt.Add(131*10*time.Minute)) {
		t.Fatal("sparse series was changed")
	}
	if empty := series(route(strings.Repeat("c", 64), start, end)); len(empty) != 0 {
		t.Fatal("an unobserved disk returned temperature samples")
	}
	f.request(t, "GET", route("invalid", start, end), nil, cookie, "", 400)
	f.request(t, "GET", route(nvme, end.Add(-721*time.Hour), end), nil, cookie, "", 400)
	if _, err := f.db.Exec(`UPDATE hosts SET smart_enabled=FALSE WHERE id=$1`, host); err != nil {
		t.Fatal(err)
	}
	if len(series(dense)) != len(points) {
		t.Fatal("disabling collection changed existing history")
	}
	if err := f.access.SetHostGrant(ctx, admin, member.ID, authz.Grant{HostID: host}, false); err != nil {
		t.Fatal(err)
	}
	f.request(t, "GET", dense, nil, cookie, "", 403)
}

func TestSmartTemperatureArchivedContinuity(t *testing.T) {
	f, _, host, server := newRDPFixture(t)
	ctx := t.Context()
	admin, _, err := f.auth.CreateUserWithRole(ctx, "archive-reader", "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO agents(id,host_id,credential_hash) VALUES ('primary',$1,'unused'),('replacement',$1,'other')`, host); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-48 * time.Hour).Truncate(5 * time.Minute)
	device := strings.Repeat("f", 64)
	// A steadily rising five-minute bucket retains only its actual first and last readings.
	_, err = f.db.Exec(`INSERT INTO disk_health_samples
(id,host_id,agent_id,device_id,policy_revision,stream_generation,sample_sequence,family,observed_at,received_at,expires_at,disk)
SELECT n+1,$1,'primary',$2,1,1,n+1,'temperature',at,at,at+interval '30 seconds',
  jsonb_build_object('identity_quality','serial','metrics',jsonb_build_object('temperature',jsonb_build_object('value',(30+n)::text)))
FROM generate_series(0,9) n CROSS JOIN LATERAL (SELECT $3::timestamptz+n*interval '30 seconds' AS at) times`, host, device, old)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.inventory.RetainHistory(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, days := range []int{7, 30} {
		points, err := server.inventory.SmartTemperature(ctx, admin, host, device, now.Add(-time.Duration(days)*24*time.Hour), now)
		if err != nil || len(points) != 2 || !points[0].BreakBefore || points[1].BreakBefore ||
			!points[0].At.Equal(old) || points[0].Value != 30 || !points[1].At.Equal(old.Add(270*time.Second)) || points[1].Value != 39 {
			t.Errorf("%dd retained endpoints should form one line: %+v, %v", days, points, err)
		}
	}

	type source struct {
		agent, version, identity                 string
		policy, generation, continuity, sequence int
	}
	insert := func(t *testing.T, device, family string, at time.Time, ttl time.Duration, s source) {
		t.Helper()
		_, err := f.db.Exec(`INSERT INTO disk_health_samples
(id,host_id,agent_id,device_id,policy_revision,stream_generation,sample_sequence,family,observed_at,received_at,expires_at,disk)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$9,$10,jsonb_build_object('identity_quality',$11::text,'sampling_version',$12::text,
  'continuity',$13::text,'metrics','{"temperature":{"value":"38"}}'::jsonb))`,
			f.ids.NewID(), host, s.agent, device, s.policy, s.generation, s.sequence, family, at, at.Add(ttl), s.identity, s.version, fmt.Sprint(s.continuity))
		if err != nil {
			t.Fatal(err)
		}
	}
	short := 30 * time.Second
	for i, tc := range []struct {
		name       string
		end        time.Time
		delta, ttl time.Duration
		gap        string
		change     func(*source)
		wantBreak  bool
	}{
		{"old exactly six minutes", old, 6 * time.Minute, short, "", nil, false},
		{"old over six even with long expiry", old, 6*time.Minute + time.Microsecond, 10 * time.Minute, "", nil, true},
		{"crossing into recent data", now.Add(-24*time.Hour + time.Minute), 3 * time.Minute, short, "", nil, true},
		{"recent past expiry and grace", now, time.Minute + time.Microsecond, short, "", nil, true},
		{"recent at expiry plus grace", now, time.Minute, short, "", nil, false},
		{"recent long expiry", now, 10 * time.Minute, 10 * time.Minute, "", nil, false},
		{"gap", old, time.Minute, short, "gap", nil, true},
		{"temperature gap", old, time.Minute, short, "temperature_gap", nil, true},
		{"agent change", old, time.Minute, short, "", func(s *source) { s.agent = "replacement" }, true},
		{"stream change", old, time.Minute, short, "", func(s *source) { s.generation++ }, true},
		{"policy change", old, time.Minute, short, "", func(s *source) { s.policy++ }, true},
		{"version change", old, time.Minute, short, "", func(s *source) { s.version = "v2" }, true},
		{"continuity change", old, time.Minute, short, "", func(s *source) { s.continuity++ }, true},
		{"unknown identity", old, time.Minute, short, "", func(s *source) { s.identity = "path" }, true},
		{"sequence rollback", old, time.Minute, short, "", func(s *source) { s.sequence = 1 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := fmt.Sprintf("%064x", i+1)
			first := tc.end.Add(-tc.delta)
			s := source{agent: "primary", version: "v1", identity: "serial", policy: 1, generation: 1, continuity: 1, sequence: 2}
			insert(t, device, "temperature", first, tc.ttl, s)
			if tc.gap != "" {
				insert(t, device, tc.gap, first.Add(tc.delta/2), tc.ttl, s)
			}
			s.sequence++
			if tc.change != nil {
				tc.change(&s)
			}
			insert(t, device, "temperature", tc.end, tc.ttl, s)
			// A historical request ending in the past still uses the Panel's retention clock.
			points, err := server.inventory.SmartTemperature(ctx, admin, host, device, first, tc.end)
			if err != nil || len(points) != 2 || !points[0].BreakBefore || points[1].BreakBefore != tc.wantBreak {
				t.Fatalf("want second break_before=%t, got %+v, %v", tc.wantBreak, points, err)
			}
		})
	}
}
