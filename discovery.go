package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// OIDs of the RITTAL-CMC-III-MIB (enterprise 2606, cmcIII = 7).
const (
	oidNumberOfDevices = "1.3.6.1.4.1.2606.7.4.1.1.2.0"
	oidNumberOfVars    = "1.3.6.1.4.1.2606.7.4.2.1.1.0"
	oidDeviceName      = "1.3.6.1.4.1.2606.7.4.1.2.1.3"  // .<device>
	oidVarName         = "1.3.6.1.4.1.2606.7.4.2.2.1.3"  // .<device>.<variable>
	oidVarType         = "1.3.6.1.4.1.2606.7.4.2.2.1.4"  // .<device>.<variable>
	oidVarValueStr     = "1.3.6.1.4.1.2606.7.4.2.2.1.10" // .<device>.<variable>
	oidVarValueInt     = "1.3.6.1.4.1.2606.7.4.2.2.1.11" // .<device>.<variable>
)

// Variable types (cmcIIIVarType) the exporter cares about.
const (
	varTypeDescription = 1
	varTypeValue       = 2
	varTypeStatus      = 7
)

// series is one exported time series and the OID its sample is read from.
type series struct {
	oid      string
	device   string
	variable string
	item     string
}

// inventory is everything a unit exposes. It is discovered once and reused on
// every scrape, so a scrape costs only two batched reads.
type inventory struct {
	values   []series
	statuses []series
}

// varIndex addresses a row of the variable table.
type varIndex struct{ device, variable int }

func (i varIndex) oid(column string) string {
	return fmt.Sprintf("%s.%d.%d", column, i.device, i.variable)
}

// parseVarIndex extracts the trailing "<device>.<variable>" of an OID.
func parseVarIndex(oid string) (varIndex, error) {
	parts := strings.Split(oid, ".")
	if len(parts) < 2 {
		return varIndex{}, fmt.Errorf("malformed variable OID %q", oid)
	}
	dev, err := strconv.Atoi(parts[len(parts)-2])
	if err != nil {
		return varIndex{}, fmt.Errorf("malformed variable OID %q", oid)
	}
	variable, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return varIndex{}, fmt.Errorf("malformed variable OID %q", oid)
	}
	return varIndex{dev, variable}, nil
}

// leaf is a single readable variable below a group, e.g. "Value" or "Status".
type leaf struct {
	name string
	oid  string
}

// group collects the variables sharing a name prefix, e.g. everything below
// "Temperature": its description plus the value and status leaves.
type group struct {
	device      string
	description string
	rawTitle    string
	values      []leaf
	statuses    []leaf
}

// discover reads the device and variable tables of a unit and derives the
// series to export.
func discover(c getter) (*inventory, error) {
	numDevices, err := getInt(c, oidNumberOfDevices)
	if err != nil {
		return nil, fmt.Errorf("read number of devices: %w", err)
	}
	numVars, err := getInt(c, oidNumberOfVars)
	if err != nil {
		return nil, fmt.Errorf("read number of variables: %w", err)
	}

	deviceNames, err := loadDeviceNames(c, numDevices)
	if err != nil {
		return nil, fmt.Errorf("read device names: %w", err)
	}

	// The variable table is sparse: probe every device/variable combination
	// and keep what exists.
	oids := make([]string, 0, numDevices*numVars)
	for dev := 1; dev <= numDevices; dev++ {
		for v := 1; v <= numVars; v++ {
			oids = append(oids, varIndex{dev, v}.oid(oidVarName))
		}
	}
	namePDUs, err := getAll(c, oids)
	if err != nil {
		return nil, fmt.Errorf("read variable names: %w", err)
	}
	var indexes []varIndex
	names := map[varIndex]string{}
	for _, pdu := range namePDUs {
		name, ok := pduString(pdu)
		if !ok {
			continue
		}
		idx, err := parseVarIndex(pdu.Name)
		if err != nil {
			return nil, err
		}
		indexes = append(indexes, idx)
		names[idx] = name
	}

	types, err := loadColumn(c, oidVarType, indexes, pduInt)
	if err != nil {
		return nil, fmt.Errorf("read variable types: %w", err)
	}
	var descIndexes []varIndex
	for _, idx := range indexes {
		if types[idx] == varTypeDescription {
			descIndexes = append(descIndexes, idx)
		}
	}
	descriptions, err := loadColumn(c, oidVarValueStr, descIndexes, pduString)
	if err != nil {
		return nil, fmt.Errorf("read variable descriptions: %w", err)
	}

	type groupKey struct{ device, prefix string }
	groups := map[groupKey]*group{}
	var order []*group
	for _, idx := range indexes {
		device, ok := deviceNames[idx.device]
		if !ok {
			device = fmt.Sprintf("Device %d", idx.device)
		}
		prefix, leafName := splitVarName(names[idx])
		key := groupKey{device, prefix}
		g, ok := groups[key]
		if !ok {
			g = &group{device: device}
			groups[key] = g
			order = append(order, g)
		}
		switch types[idx] {
		case varTypeDescription:
			g.description = descriptions[idx]
			g.rawTitle = names[idx]
		case varTypeValue:
			g.values = append(g.values, leaf{leafName, idx.oid(oidVarValueStr)})
		case varTypeStatus:
			g.statuses = append(g.statuses, leaf{leafName, idx.oid(oidVarValueInt)})
		}
	}

	inv := &inventory{}
	for _, g := range order {
		// Groups without a description cannot be named and are not exported.
		if g.description == "" {
			continue
		}
		inv.values = append(inv.values, g.series(g.values, " Value")...)
		inv.statuses = append(inv.statuses, g.series(g.statuses, " Status")...)
	}
	return inv, nil
}

func getInt(c getter, oid string) (int, error) {
	pdus, err := getAll(c, []string{oid})
	if err != nil {
		return 0, err
	}
	if len(pdus) != 1 {
		return 0, fmt.Errorf("%s does not exist on the agent", oid)
	}
	v, ok := pduInt(pdus[0])
	if !ok {
		return 0, fmt.Errorf("%s has unexpected type %v", oid, pdus[0].Type)
	}
	return v, nil
}

func loadDeviceNames(c getter, numDevices int) (map[int]string, error) {
	oids := make([]string, 0, numDevices)
	for dev := 1; dev <= numDevices; dev++ {
		oids = append(oids, fmt.Sprintf("%s.%d", oidDeviceName, dev))
	}
	pdus, err := getAll(c, oids)
	if err != nil {
		return nil, err
	}
	names := make(map[int]string, len(pdus))
	for _, pdu := range pdus {
		name, ok := pduString(pdu)
		if !ok {
			continue
		}
		dev, err := strconv.Atoi(pdu.Name[strings.LastIndex(pdu.Name, ".")+1:])
		if err != nil {
			return nil, fmt.Errorf("malformed device OID %q", pdu.Name)
		}
		names[dev] = name
	}
	return names, nil
}

// loadColumn reads one column of the variable table for the given rows. Rows
// that are missing or of an unexpected type are left out of the result.
func loadColumn[T any](c getter, column string, rows []varIndex, convert func(pdu) (T, bool)) (map[varIndex]T, error) {
	oids := make([]string, len(rows))
	for i, idx := range rows {
		oids[i] = idx.oid(column)
	}
	pdus, err := getAll(c, oids)
	if err != nil {
		return nil, err
	}
	out := make(map[varIndex]T, len(pdus))
	for _, p := range pdus {
		v, ok := convert(p)
		if !ok {
			continue
		}
		idx, err := parseVarIndex(p.Name)
		if err != nil {
			return nil, err
		}
		out[idx] = v
	}
	return out, nil
}

// splitVarName splits "Sockets.Socket 1.Power.Value" into the group prefix
// "Sockets.Socket 1.Power" and the leaf "Value".
func splitVarName(name string) (prefix, leafName string) {
	i := strings.LastIndex(name, ".")
	if i < 0 {
		return "", name
	}
	return name[:i], name[i+1:]
}

var (
	socketTitle  = regexp.MustCompile(`Sockets\.(Socket \d+)\.([^.]+)\..*`)
	airTempTitle = regexp.MustCompile(`Air Temp.(Server (Out|In).(\w+))`)
	fanTitle     = regexp.MustCompile(`Fans.Current Speed.(Fan\d)`)
	remoteTitle  = regexp.MustCompile(`(Fans|Control Valve)\.Remote`)
)

// titleLabels derives the "variable" and "item" labels for groups that repeat
// per socket, fan or sensor. item is empty for all other groups.
func titleLabels(rawTitle string) (variable, item string) {
	if m := socketTitle.FindStringSubmatch(rawTitle); m != nil {
		item, variable = m[1], m[2]
	}
	if m := airTempTitle.FindStringSubmatch(rawTitle); m != nil {
		item, variable = m[2], "Temperature "+m[3]
	}
	if m := fanTitle.FindStringSubmatch(rawTitle); m != nil {
		item, variable = m[1], "Speed"
	}
	if m := remoteTitle.FindString(rawTitle); m != "" {
		item = m
	}
	return variable, item
}

// series labels the given leaves. Groups without an item are named after their
// description and leaf, with the redundant suffix (" Value"/" Status") removed.
func (g *group) series(leaves []leaf, suffix string) []series {
	variable, item := titleLabels(g.rawTitle)
	out := make([]series, 0, len(leaves))
	for _, l := range leaves {
		name := variable
		if item == "" {
			name = strings.TrimSuffix(g.description+" "+l.name, suffix)
		}
		out = append(out, series{oid: l.oid, device: g.device, variable: name, item: item})
	}
	return out
}
