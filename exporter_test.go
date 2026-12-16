package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gosnmp/gosnmp"
)

// fakeAgent is an in-memory SNMP agent. Values are either int or string.
type fakeAgent struct {
	vars map[string]any
	// maxPerGet makes the agent answer tooBig to larger requests (0 = no limit).
	maxPerGet int
	// errorStatus is returned for every request if set.
	errorStatus gosnmp.SNMPError
	gets        int
}

func (f *fakeAgent) Get(oids []string) (*gosnmp.SnmpPacket, error) {
	f.gets++
	if f.errorStatus != gosnmp.NoError {
		return &gosnmp.SnmpPacket{Error: f.errorStatus}, nil
	}
	if f.maxPerGet > 0 && len(oids) > f.maxPerGet {
		return &gosnmp.SnmpPacket{Error: gosnmp.TooBig}, nil
	}
	pkt := &gosnmp.SnmpPacket{}
	for _, oid := range oids {
		v := gosnmp.SnmpPDU{Name: "." + oid, Type: gosnmp.NoSuchInstance}
		switch x := f.vars[oid].(type) {
		case int:
			v.Type, v.Value = gosnmp.Integer, x
		case string:
			v.Type, v.Value = gosnmp.OctetString, []byte(x)
		}
		pkt.Variables = append(pkt.Variables, v)
	}
	return pkt, nil
}

func (f *fakeAgent) Close() error { return nil }

func (f *fakeAgent) dial(context.Context, string, string) (session, error) { return f, nil }

// addVar adds a row to the variable table of the fake agent.
func (f *fakeAgent) addVar(dev, idx int, name string, typ int, value any) {
	i := varIndex{dev, idx}
	f.vars[i.oid(oidVarName)] = name
	f.vars[i.oid(oidVarType)] = typ
	switch v := value.(type) {
	case string:
		f.vars[i.oid(oidVarValueStr)] = v
	case int:
		f.vars[i.oid(oidVarValueInt)] = v
	}
}

// newFakeUnit returns an agent that looks like a PDU with an attached
// temperature sensor.
func newFakeUnit() *fakeAgent {
	f := &fakeAgent{vars: map[string]any{
		oidNumberOfDevices:   2,
		oidNumberOfVars:      8,
		oidDeviceName + ".1": "PDU-Controller",
		oidDeviceName + ".2": "CMCIII-TMP",
	}}
	f.addVar(1, 1, "Sockets.Socket 1.Power.DescName", varTypeDescription, "Power")
	f.addVar(1, 2, "Sockets.Socket 1.Power.Value", varTypeValue, "120.5 W")
	f.addVar(1, 3, "Sockets.Socket 1.Power.Status", varTypeStatus, 4)
	f.addVar(1, 4, "Sockets.Socket 2.Power.DescName", varTypeDescription, "Power")
	f.addVar(1, 5, "Sockets.Socket 2.Power.Value", varTypeValue, "0 W")
	f.addVar(1, 6, "Sockets.Socket 2.Power.Status", varTypeStatus, 10)
	// Maps to the same labels as variable 2 and must be dropped.
	f.addVar(1, 7, "Sockets.Socket 1.Power.Value2", varTypeValue, "999 W")

	f.addVar(2, 1, "Temperature.DescName", varTypeDescription, "Room Temperature")
	f.addVar(2, 2, "Temperature.Value", varTypeValue, "-3.50 °C")
	f.addVar(2, 3, "Temperature.Status", varTypeStatus, 4)
	f.addVar(2, 4, "Temperature.SetPtHighAlarm", varTypeValue, "35.00 °C")
	f.addVar(2, 5, "Temperature.Category", varTypeValue, "n/a") // not numeric
	f.addVar(2, 6, "Orphan.Value", varTypeValue, "1")           // group without description
	f.addVar(2, 7, "Orphan.Command", 99, "ignored")             // unknown type
	return f
}

var testConfig = &Config{
	Community: "public",
	Targets:   []Target{{Alias: "pdu-1", Host: "pdu-1.example.edu", Type: "pdu"}},
}

func newTestExporter(agent *fakeAgent) *exporter {
	return newExporter(testConfig, agent.dial, slog.New(slog.DiscardHandler), 0)
}

func scrape(t *testing.T, e *exporter, query string) (int, []string) {
	t.Helper()
	rec := httptest.NewRecorder()
	e.handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics"+query, nil))
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "rittal_scrape_duration_seconds") {
			continue
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return rec.Code, lines
}

func TestScrape(t *testing.T) {
	agent := newFakeUnit()
	e := newTestExporter(agent)
	e.runDiscovery(t.Context())

	want := []string{
		`rittal_status{device="CMCIII-TMP",item="",type="pdu",variable="Room Temperature"} 4`,
		`rittal_status{device="PDU-Controller",item="Socket 1",type="pdu",variable="Power"} 4`,
		`rittal_status{device="PDU-Controller",item="Socket 2",type="pdu",variable="Power"} 10`,
		`rittal_up 1`,
		`rittal_value{device="CMCIII-TMP",item="",type="pdu",variable="Room Temperature SetPtHighAlarm"} 35`,
		`rittal_value{device="CMCIII-TMP",item="",type="pdu",variable="Room Temperature"} -3.5`,
		`rittal_value{device="PDU-Controller",item="Socket 1",type="pdu",variable="Power"} 120.5`,
		`rittal_value{device="PDU-Controller",item="Socket 2",type="pdu",variable="Power"} 0`,
	}
	for _, name := range []string{"pdu-1", "pdu-1.example.edu"} {
		code, got := scrape(t, e, "?target="+name)
		if code != http.StatusOK {
			t.Fatalf("target %s: status %d", name, code)
		}
		if !slices.Equal(got, want) {
			t.Errorf("target %s:\n got: %s\nwant: %s", name, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
		}
	}

	// A scrape must not walk the tables again: one GET for values, one for statuses.
	before := agent.gets
	scrape(t, e, "?target=pdu-1")
	if n := agent.gets - before; n != 2 {
		t.Errorf("scrape issued %d SNMP requests, want 2", n)
	}
}

func TestScrapeFailures(t *testing.T) {
	t.Run("not discovered yet", func(t *testing.T) {
		code, got := scrape(t, newTestExporter(newFakeUnit()), "?target=pdu-1")
		if code != http.StatusOK || !slices.Equal(got, []string{"rittal_up 0"}) {
			t.Errorf("got %d %v", code, got)
		}
	})
	t.Run("unit unreachable", func(t *testing.T) {
		e := newTestExporter(newFakeUnit())
		e.runDiscovery(t.Context())
		e.dial = func(context.Context, string, string) (session, error) {
			return nil, errors.New("timeout")
		}
		code, got := scrape(t, e, "?target=pdu-1")
		if code != http.StatusOK || !slices.Equal(got, []string{"rittal_up 0"}) {
			t.Errorf("got %d %v", code, got)
		}
	})
	t.Run("bad requests", func(t *testing.T) {
		e := newTestExporter(newFakeUnit())
		for query, want := range map[string]int{
			"":                       http.StatusBadRequest,
			"?target=":               http.StatusBadRequest,
			"?target=a&target=b":     http.StatusBadRequest,
			"?target=unknown":        http.StatusNotFound,
			"?target=pdu-1&x=y":      http.StatusOK,
			"?module=x&target=pdu-1": http.StatusOK,
		} {
			if code, _ := scrape(t, e, query); code != want {
				t.Errorf("%q: status %d, want %d", query, code, want)
			}
		}
	})
}

func TestDiscoverSparseDeviceTable(t *testing.T) {
	// Device 1 has no name; device 2 must still get its own name.
	agent := newFakeUnit()
	delete(agent.vars, oidDeviceName+".1")
	inv, err := discover(agent)
	if err != nil {
		t.Fatal(err)
	}
	devices := map[string]bool{}
	for _, s := range inv.values {
		devices[s.device] = true
	}
	if !devices["Device 1"] || !devices["CMCIII-TMP"] || len(devices) != 2 {
		t.Errorf("unexpected devices: %v", devices)
	}
}

func TestDiscoverError(t *testing.T) {
	_, err := discover(&fakeAgent{vars: map[string]any{}})
	if err == nil {
		t.Fatal("expected an error for an agent without the Rittal MIB")
	}
}

func TestTitleLabels(t *testing.T) {
	for title, want := range map[string][2]string{
		"Sockets.Socket 12.Current.DescName":   {"Current", "Socket 12"},
		"Air.Air Temp.Server In.Top.DescName":  {"Temperature Top", "In"},
		"Air.Air Temp.Server Out.Bottom.Value": {"Temperature Bottom", "Out"},
		"Fans.Current Speed.Fan3.DescName":     {"Speed", "Fan3"},
		"Fans.Remote.DescName":                 {"", "Fans.Remote"},
		"Control Valve.Remote.DescName":        {"", "Control Valve.Remote"},
		"Temperature.DescName":                 {"", ""},
	} {
		variable, item := titleLabels(title)
		if got := [2]string{variable, item}; got != want {
			t.Errorf("%q: got %q, want %q", title, got, want)
		}
	}
}

func TestGetAll(t *testing.T) {
	vars := map[string]any{}
	var oids []string
	for i := range 120 {
		oid := fmt.Sprintf("1.2.3.%d", i)
		oids = append(oids, oid)
		if i%2 == 0 {
			vars[oid] = i
		}
	}

	t.Run("batches", func(t *testing.T) {
		agent := &fakeAgent{vars: vars}
		pdus, err := getAll(agent, oids)
		if err != nil {
			t.Fatal(err)
		}
		if len(pdus) != 60 || agent.gets != 3 {
			t.Errorf("got %d variables in %d requests, want 60 in 3", len(pdus), agent.gets)
		}
		if pdus[1].Name != "1.2.3.2" {
			t.Errorf("unexpected name %q", pdus[1].Name)
		}
	})
	t.Run("shrinks batches on tooBig", func(t *testing.T) {
		pdus, err := getAll(&fakeAgent{vars: vars, maxPerGet: 7}, oids)
		if err != nil {
			t.Fatal(err)
		}
		if len(pdus) != 60 {
			t.Errorf("got %d variables, want 60", len(pdus))
		}
	})
	t.Run("fails on error status", func(t *testing.T) {
		agent := &fakeAgent{vars: vars, errorStatus: gosnmp.GenErr}
		if _, err := getAll(agent, oids); err == nil {
			t.Fatal("expected an error")
		}
		if agent.gets != 1 {
			t.Errorf("request was repeated %d times", agent.gets)
		}
	})
}

func TestLoadConfig(t *testing.T) {
	write := func(content string) string {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	cfg, err := loadConfig("config.yaml") // the example shipped with the repository
	if err != nil {
		t.Fatal(err)
	}
	if target, ok := cfg.find("pdu-1"); !ok || target.Host != "pdu-1.admin.example.edu" || target.Type != "pdu" {
		t.Errorf("unexpected target %+v", target)
	}
	if _, ok := cfg.find(""); ok {
		t.Error("empty name must not match a target without alias")
	}

	for name, content := range map[string]string{
		"no community": "targets: [{host: a}]",
		"no host":      "community: public\ntargets: [{alias: a}]",
		"invalid yaml": "community: [",
	} {
		if _, err := loadConfig(write(content)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := loadConfig(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("expected an error for a missing file")
	}
}
