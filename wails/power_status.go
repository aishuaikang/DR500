package main

import (
	"fmt"
	"slices"
	"time"

	"dr500/protocol"
)

const (
	PowerQueryPending      = "pending"
	PowerQueryConfirmed    = "confirmed"
	PowerQueryError        = "error"
	PowerQueryStale        = "stale"
	PowerKindWideband      = "wideband"
	widebandAmplifierCount = 4
)

// PowerAmplifierState describes one physical amplifier. Nil readings mean that
// no matching device measurement has been received; an actual zero stays zero.
type PowerAmplifierState struct {
	ID               string   `json:"id"`
	Kind             string   `json:"kind"`
	Address          int      `json:"address"`
	VoltageMV        *int     `json:"voltageMV"`
	CurrentMA        *int     `json:"currentMA"`
	ElectricalPowerW *float64 `json:"electricalPowerW"`
	RFPowerDBM       *float64 `json:"rfPowerDBM"`
	OutputEnabled    *bool    `json:"outputEnabled"`
	TemperatureC     *int     `json:"temperatureC"`
	FaultFlags       *int     `json:"faultFlags"`
	FaultText        string   `json:"faultText"`
	HeartbeatCount   *int     `json:"heartbeatCount"`
	UpdatedAt        string   `json:"updatedAt"`
	QueryState       string   `json:"queryState"`
	QueryError       string   `json:"queryError"`
	Source           string   `json:"source"`
}

// SignalPowerState identifies the physical reading used by a digital source.
// Several source views may share the same physical amplifier measurement.
type SignalPowerState struct {
	Source         int                  `json:"source"`
	Name           string               `json:"name"`
	PowerAmplifier *int                 `json:"powerAmplifier"`
	RouteState     string               `json:"routeState"`
	Reading        *PowerAmplifierState `json:"reading"`
}

type powerQueryRequest struct {
	source        int
	pa            int
	description   string
	specialStatus string
	deduplicate   bool
}

func initialPowerAmplifiers() []PowerAmplifierState {
	states := make([]PowerAmplifierState, widebandAmplifierCount)
	for index := range widebandAmplifierCount {
		states[index] = PowerAmplifierState{
			ID: fmt.Sprintf("wideband-%d", index+1), Kind: PowerKindWideband,
			Address: index + 1, QueryState: PowerQueryStale, QueryError: "尚未查询",
		}
	}
	return states
}

func (c *Controller) signalPowersLocked() []SignalPowerState {
	states := make([]SignalPowerState, 6)
	for index := range states {
		source := index + 1
		states[index] = SignalPowerState{Source: source, Name: fmt.Sprintf("Signal%02d", source)}
		if source <= 5 {
			c.setSignalPowerReadingLocked(&states[index], min(source, widebandAmplifierCount), "fixed")
		}
	}
	routePA, routeState := c.lastConfirmedSignal6PA, "unknown"
	if isWidebandPowerAddress(routePA) {
		routeState = "last-known"
	}
	if c.state.Connection.Phase == "connected" && !c.specialProblems[6].unconfirmed {
		for _, output := range c.state.Special.ActiveOutputs {
			if output.Source == 6 && isWidebandPowerAddress(output.PowerAmplifier) {
				routePA, routeState = output.PowerAmplifier, "active"
				break
			}
		}
	}
	c.setSignalPowerReadingLocked(&states[5], routePA, routeState)
	return states
}

func (c *Controller) setSignalPowerReadingLocked(state *SignalPowerState, pa int, routeState string) {
	state.RouteState = routeState
	reading := c.widebandPowerStateLocked(pa)
	if reading == nil {
		return
	}
	state.PowerAmplifier = &pa
	copy := clonePowerAmplifier(*reading)
	state.Reading = &copy
}

func isWidebandPowerAddress(address int) bool {
	return address >= 1 && address <= widebandAmplifierCount
}

func (c *Controller) widebandPowerStateLocked(address int) *PowerAmplifierState {
	if !isWidebandPowerAddress(address) || address > len(c.state.PowerAmplifiers) {
		return nil
	}
	state := &c.state.PowerAmplifiers[address-1]
	if state.Kind != PowerKindWideband || state.Address != address {
		return nil
	}
	return state
}

func clonePowerValue[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func clonePowerAmplifiers(states []PowerAmplifierState) []PowerAmplifierState {
	cloned := slices.Clone(states)
	for index := range cloned {
		cloned[index] = clonePowerAmplifier(cloned[index])
	}
	return cloned
}

func clonePowerAmplifier(state PowerAmplifierState) PowerAmplifierState {
	state.VoltageMV = clonePowerValue(state.VoltageMV)
	state.CurrentMA = clonePowerValue(state.CurrentMA)
	state.ElectricalPowerW = clonePowerValue(state.ElectricalPowerW)
	state.RFPowerDBM = clonePowerValue(state.RFPowerDBM)
	state.OutputEnabled = clonePowerValue(state.OutputEnabled)
	state.TemperatureC = clonePowerValue(state.TemperatureC)
	state.FaultFlags = clonePowerValue(state.FaultFlags)
	state.HeartbeatCount = clonePowerValue(state.HeartbeatCount)
	return state
}

func (c *Controller) hasPendingPowerQueryLocked(address int) bool {
	if !isWidebandPowerAddress(address) {
		return false
	}
	return slices.ContainsFunc(c.pendingSpecialStatuses, func(query pendingPAQuery) bool {
		return query.pa == address
	})
}

// commandMu covers both registration and the write. Even a reply received while
// Write is still returning cannot run before its pending query is registered.
func (c *Controller) sendPAStatusQueryLocked(request powerQueryRequest) error {
	unknownSignal6Route := request.source == 6 && request.pa == 0
	if !isWidebandPowerAddress(request.pa) && !unknownSignal6Route {
		return c.reportError(fmt.Errorf("功放状态查询仅支持宽带功放1～4"))
	}
	c.mu.Lock()
	if request.deduplicate && c.hasPendingPowerQueryLocked(request.pa) {
		c.mu.Unlock()
		return nil
	}
	c.nextPAQueryID++
	query := pendingPAQuery{
		id: c.nextPAQueryID, source: request.source, pa: request.pa,
		deadline: time.Now().Add(replyTimeout),
	}
	c.pendingSpecialStatuses = append(c.pendingSpecialStatuses, query)
	if state := c.widebandPowerStateLocked(query.pa); state != nil {
		state.QueryState, state.QueryError = PowerQueryPending, ""
	}
	if request.specialStatus != "" {
		c.state.Special.PAStatus, c.state.Special.PATone = request.specialStatus, "warning"
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	if err := c.sendCommand(request.source, 0x13, nil, request.description); err != nil {
		c.mu.Lock()
		if slices.ContainsFunc(c.pendingSpecialStatuses, func(pending pendingPAQuery) bool { return pending.id == query.id }) {
			c.pendingSpecialStatuses = slices.DeleteFunc(c.pendingSpecialStatuses, func(pending pendingPAQuery) bool {
				return pending.id == query.id
			})
			c.failPowerQueryLocked(query, err.Error())
			if c.state.Connection.Phase != "connected" {
				c.stalePowerAmplifiersLocked("设备未连接，测量值尚未刷新")
			}
			snapshot = c.changedLocked()
			c.mu.Unlock()
			c.publish(snapshot)
		} else {
			c.mu.Unlock()
		}
		return err
	}
	return nil
}

func (c *Controller) acceptPowerStatusLocked(address int, status protocol.PowerAmplifierStatus) {
	state := c.widebandPowerStateLocked(address)
	if state == nil {
		return
	}
	voltageMV, currentMA := status.VoltageMV, status.CurrentMA
	electricalPowerW := float64(voltageMV) * float64(currentMA) / 1_000_000
	rfPowerDBM, outputEnabled := status.PowerDBM, status.OutputEnabled
	temperatureC, faultFlags := status.TemperatureC, int(status.FaultFlags)
	heartbeatCount := int(status.HeartbeatCount)
	state.VoltageMV, state.CurrentMA = &voltageMV, &currentMA
	state.ElectricalPowerW, state.RFPowerDBM = &electricalPowerW, &rfPowerDBM
	state.OutputEnabled, state.TemperatureC = &outputEnabled, &temperatureC
	state.FaultFlags, state.HeartbeatCount = &faultFlags, &heartbeatCount
	state.FaultText = status.FaultText()
	state.UpdatedAt, state.Source = time.Now().Format(time.RFC3339Nano), "actual"
	state.QueryState, state.QueryError = PowerQueryConfirmed, ""
	if c.hasPendingPowerQueryLocked(address) {
		state.QueryState = PowerQueryPending
	}
}

func (c *Controller) failPowerQueryLocked(query pendingPAQuery, message string) {
	state := c.widebandPowerStateLocked(query.pa)
	if state == nil {
		return
	}
	state.QueryState, state.QueryError = PowerQueryError, message
}

func (c *Controller) stalePowerAmplifiersLocked(message string) {
	for index := range c.state.PowerAmplifiers {
		state := &c.state.PowerAmplifiers[index]
		if state.Kind != PowerKindWideband {
			continue
		}
		state.QueryState, state.QueryError = PowerQueryStale, message
	}
}

// InvalidatePowerReadings retires measurements and queries from before an
// output transition. Readings stay visible as history until a fresh query ACK.
func (c *Controller) InvalidatePowerReadings() {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.Lock()
	c.pendingSpecialStatuses = nil
	c.stalePowerAmplifiersLocked("输出正在切换，等待功放状态重新读回")
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func powerQueryFailure(source int, detail string) string {
	return fmt.Sprintf("Signal%02d 功放状态查询失败：%s", source, detail)
}
