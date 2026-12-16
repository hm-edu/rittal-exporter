package main

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const statusHelp = "Status of a variable as reported by the unit: " +
	"1=not available, 2=configuration changed, 3=error, 4=OK, 5=alarm, " +
	"6=high warning, 7=low alarm, 8=high alarm, 9=low warning, " +
	"10=output off, 11=output on, 12=door open, 13=door closed, 14=door locked, " +
	"15=door unlocked (remote input), 16=door unlocked (reader or keypad), " +
	"17=door unlocked (SNMP set), 18=door unlocked (web), 19=door unlocked (timer), " +
	"20=no access, 21=orientation PSM unit circuit 1, 22=orientation PSM unit circuit 2, " +
	"23=battery low (wireless sensor), 24=sensor cable broken, 25=sensor cable short, " +
	"26=sensor calibration in progress, 27=sensor inactive, 28=sensor active, 29=no power (PSM)."

var (
	seriesLabels = []string{"device", "variable", "type", "item"}

	valueDesc = prometheus.NewDesc("rittal_value",
		"Numeric reading of a variable (temperature, power, fan speed, ...) as reported by the unit.",
		seriesLabels, nil)
	statusDesc = prometheus.NewDesc("rittal_status", statusHelp, seriesLabels, nil)
	upDesc     = prometheus.NewDesc("rittal_up",
		"Whether the last scrape of the unit succeeded (1) or not (0).", nil, nil)
	durationDesc = prometheus.NewDesc("rittal_scrape_duration_seconds",
		"Time the SNMP scrape of the unit took.", nil, nil)

	// numberPattern finds the number in readings such as "23.5 °C".
	numberPattern = regexp.MustCompile(`-?\d[\d,]*\.?\d*`)

	errNotDiscovered = errors.New("unit has not been discovered yet")
)

// collector scrapes a single unit. A new one is created for every request so
// the SNMP reads are bound to the request's context.
type collector struct {
	ctx       context.Context
	target    Target
	community string
	inventory *inventory
	dial      dialFunc
	logger    *slog.Logger
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- valueDesc
	ch <- statusDesc
	ch <- upDesc
	ch <- durationDesc
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	start := time.Now()
	up := 1.0
	if err := c.scrape(ch); err != nil {
		up = 0
		c.logger.Error("Scrape failed", "err", err)
	}
	ch <- prometheus.MustNewConstMetric(upDesc, prometheus.GaugeValue, up)
	ch <- prometheus.MustNewConstMetric(durationDesc, prometheus.GaugeValue, time.Since(start).Seconds())
}

func (c *collector) scrape(ch chan<- prometheus.Metric) error {
	if c.inventory == nil {
		return errNotDiscovered
	}
	s, err := c.dial(c.ctx, c.target.Host, c.community)
	if err != nil {
		return err
	}
	defer s.Close() //nolint:errcheck // nothing to do about a failed close of a UDP socket

	err = c.read(s, ch, valueDesc, c.inventory.values, func(v pdu) (float64, bool) {
		raw, ok := pduString(v)
		if !ok {
			return 0, false
		}
		f, err := strconv.ParseFloat(numberPattern.FindString(raw), 64)
		return f, err == nil
	})
	if err != nil {
		return err
	}
	return c.read(s, ch, statusDesc, c.inventory.statuses, func(v pdu) (float64, bool) {
		i, ok := pduInt(v)
		return float64(i), ok
	})
}

// read fetches the samples of all given series and emits those that parse.
func (c *collector) read(s getter, ch chan<- prometheus.Metric, desc *prometheus.Desc, all []series, parse func(pdu) (float64, bool)) error {
	oids := make([]string, len(all))
	byOID := make(map[string]series, len(all))
	for i, sr := range all {
		oids[i] = sr.oid
		byOID[sr.oid] = sr
	}
	pdus, err := getAll(s, oids)
	if err != nil {
		return err
	}

	// Different variables can map to the same label set. Prometheus rejects
	// duplicates, so only the first one is exported.
	type labelSet struct{ device, variable, item string }
	seen := make(map[labelSet]struct{}, len(pdus))
	for _, v := range pdus {
		sr, ok := byOID[v.Name]
		if !ok {
			continue
		}
		value, ok := parse(v)
		if !ok {
			continue
		}
		key := labelSet{sr.device, sr.variable, sr.item}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, value,
			sr.device, sr.variable, c.target.Type, sr.item)
	}
	return nil
}
