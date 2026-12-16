package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/gosnmp/gosnmp"
)

const (
	snmpPort    = 161
	snmpTimeout = 30 * time.Second
	// maxOidsPerGet is the number of OIDs requested in a single GET. It is
	// halved on the fly when an agent answers with tooBig.
	maxOidsPerGet = 50
)

// getter is the subset of an SNMP session needed to read values.
type getter interface {
	Get(oids []string) (*gosnmp.SnmpPacket, error)
}

// session is an open SNMP session.
type session interface {
	getter
	Close() error
}

// dialFunc opens an SNMP session to host. It exists so tests can replace the
// network with a fake agent.
type dialFunc func(ctx context.Context, host, community string) (session, error)

type gosnmpSession struct{ *gosnmp.GoSNMP }

func (s gosnmpSession) Close() error {
	if s.Conn == nil {
		return nil
	}
	return s.Conn.Close()
}

// dialSNMP opens an SNMPv2c session. Requests are aborted when ctx is done.
func dialSNMP(ctx context.Context, host, community string) (session, error) {
	s := &gosnmp.GoSNMP{
		Context:   ctx,
		Target:    host,
		Port:      snmpPort,
		Transport: "udp",
		Community: community,
		Version:   gosnmp.Version2c,
		Timeout:   snmpTimeout,
		MaxOids:   gosnmp.MaxOids,
	}
	if err := s.Connect(); err != nil {
		return nil, fmt.Errorf("connect to %s: %w", host, err)
	}
	return gosnmpSession{s}, nil
}

// getAll fetches oids in batches and returns every variable that exists on the
// agent, in request order. OID names in the result carry no leading dot.
func getAll(c getter, oids []string) ([]gosnmp.SnmpPDU, error) {
	out := make([]gosnmp.SnmpPDU, 0, len(oids))
	batch := maxOidsPerGet
	for len(oids) > 0 {
		n := min(batch, len(oids))
		pkt, err := c.Get(oids[:n])
		if err != nil {
			return nil, err
		}
		if pkt.Error == gosnmp.TooBig && n > 1 {
			batch = n / 2
			continue
		}
		if pkt.Error != gosnmp.NoError {
			return nil, fmt.Errorf("agent returned error status %v for %s", pkt.Error, oids[0])
		}
		for _, v := range pkt.Variables {
			if v.Type == gosnmp.NoSuchObject || v.Type == gosnmp.NoSuchInstance {
				continue
			}
			v.Name = strings.TrimPrefix(v.Name, ".")
			out = append(out, v)
		}
		oids = oids[n:]
	}
	return out, nil
}

// pduInt returns the value of an integer-typed variable.
func pduInt(v gosnmp.SnmpPDU) (int, bool) {
	switch v.Type {
	case gosnmp.Integer, gosnmp.Counter32, gosnmp.Gauge32, gosnmp.Uinteger32, gosnmp.TimeTicks, gosnmp.Counter64:
		return int(gosnmp.ToBigInt(v.Value).Int64()), true
	default:
		return 0, false
	}
}

// pduString returns the value of an OCTET STRING variable.
func pduString(v gosnmp.SnmpPDU) (string, bool) {
	switch s := v.Value.(type) {
	case []byte:
		return string(s), true
	case string:
		return s, true
	default:
		return "", false
	}
}

// pdu is a single SNMP variable binding.
type pdu = gosnmp.SnmpPDU
