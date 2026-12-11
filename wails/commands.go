package main

import (
	"errors"
	"fmt"
	"strings"

	"dr500/protocol"
)

type LegacyFrequencyInput struct {
	Address  int `json:"address"`
	StartMHz int `json:"startMHz"`
	StopMHz  int `json:"stopMHz"`
}

type NarrowInput struct {
	Address int  `json:"address"`
	Enabled bool `json:"enabled"`
}

type SpecialRequest struct {
	Source          int    `json:"source"`
	Mode            int    `json:"mode"`
	DurationSeconds int    `json:"durationSeconds"`
	CenterMHz       int    `json:"centerMHz"`
	OffsetKHz       int    `json:"offsetKHz"`
	FrequenciesText string `json:"frequenciesText"`
	Bandwidth       int    `json:"bandwidth"`
	BandwidthsText  string `json:"bandwidthsText"`
}

type AttenuationRequest struct {
	Source          int     `json:"source"`
	Mode            int     `json:"mode"`
	CenterMHz       int     `json:"centerMHz"`
	FrequenciesText string  `json:"frequenciesText"`
	DB              float64 `json:"db"`
}

type SpecialPreview struct {
	RouteHint            string `json:"routeHint"`
	IndependentBandwidth bool   `json:"independentBandwidth"`
	Error                string `json:"error"`
}

func (c *Controller) LegacyEnable(address int, enabled bool) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	payload, err := protocol.LegacyEnablePayload([]protocol.LegacyEnableEntry{{Address: address, Enabled: enabled}})
	if err != nil {
		return c.reportError(err)
	}
	verb := "关闭链路"
	if enabled {
		verb = "开启链路"
	}
	if err := c.sendCommand(address, 0x21, payload, fmt.Sprintf("Signal%02d %s", address, verb)); err != nil {
		return err
	}
	c.mu.Lock()
	c.state.Legacy[address-1].Status = "命令已发送：" + verb
	c.state.Legacy[address-1].Tone = "neutral"
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) LegacyFrequency(address, startMHz, stopMHz int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	entry := protocol.LegacyFrequencyEntry{Address: address, StartMHz: startMHz, StopMHz: stopMHz}
	payload, err := protocol.LegacyFrequencyPayload([]protocol.LegacyFrequencyEntry{entry})
	if err != nil {
		return c.reportError(err)
	}
	if err := c.sendCommand(address, 0x28, payload, fmt.Sprintf("%d～%dMHz", startMHz, stopMHz)); err != nil {
		return err
	}
	c.mu.Lock()
	c.state.Legacy[address-1].StartMHz = startMHz
	c.state.Legacy[address-1].StopMHz = stopMHz
	c.state.Legacy[address-1].Status = "频段设置命令已发送"
	c.state.Legacy[address-1].Tone = "neutral"
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) LegacyFrequencyQuery(address int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	payload, err := protocol.LegacyFrequencyQueryPayload(address)
	if err != nil {
		return c.reportError(err)
	}
	return c.sendCommand(address, 0x28, payload, fmt.Sprintf("查询Signal%02d频段", address))
}

func (c *Controller) LegacyStatusQuery(address int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if _, ok := protocol.LegacyBands[address]; !ok {
		return c.reportError(errors.New("普通信号地址必须是1～4"))
	}
	return c.sendCommand(address, 0x13, nil, fmt.Sprintf("查询Signal%02d状态", address))
}

func (c *Controller) BatchLegacyEnable(addresses []int, enabled bool) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if len(addresses) == 0 {
		return c.reportError(errors.New("请先选择至少一个普通信号源"))
	}
	entries := make([]protocol.LegacyEnableEntry, len(addresses))
	for index, address := range addresses {
		entries[index] = protocol.LegacyEnableEntry{Address: address, Enabled: enabled}
	}
	payload, err := protocol.LegacyEnablePayload(entries)
	if err != nil {
		return c.reportError(err)
	}
	verb := "关闭"
	if enabled {
		verb = "开启"
	}
	return c.sendCommand(0xFF, 0x21, payload, "批量"+verb+"Signal01～04")
}

func (c *Controller) BatchLegacyFrequency(entries []LegacyFrequencyInput) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if len(entries) == 0 {
		return c.reportError(errors.New("请先选择至少一个普通信号源"))
	}
	values := make([]protocol.LegacyFrequencyEntry, len(entries))
	for index, entry := range entries {
		values[index] = protocol.LegacyFrequencyEntry(entry)
	}
	payload, err := protocol.LegacyFrequencyPayload(values)
	if err != nil {
		return c.reportError(err)
	}
	if err := c.sendCommand(0xFF, 0x28, payload, "批量设置普通信号频段"); err != nil {
		return err
	}
	c.mu.Lock()
	for _, entry := range entries {
		c.state.Legacy[entry.Address-1].StartMHz = entry.StartMHz
		c.state.Legacy[entry.Address-1].StopMHz = entry.StopMHz
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) Narrowband(entries []NarrowInput) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if len(entries) == 0 {
		return c.reportError(errors.New("请先选择窄带通道"))
	}
	values := make([]protocol.NarrowbandEntry, len(entries))
	parts := make([]string, len(entries))
	for index, entry := range entries {
		values[index] = protocol.NarrowbandEntry(entry)
		verb := "关"
		if entry.Enabled {
			verb = "开"
		}
		parts[index] = fmt.Sprintf("窄带%d=%s", entry.Address, verb)
	}
	payload, err := protocol.NarrowbandPayload(values)
	if err != nil {
		return c.reportError(err)
	}
	if err := c.sendCommand(0xFF, 0x2C, payload, strings.Join(parts, ", ")); err != nil {
		return err
	}
	c.mu.Lock()
	c.lastNarrowCommand = make(map[int]bool, len(entries))
	for _, entry := range entries {
		c.lastNarrowCommand[entry.Address] = entry.Enabled
		verb := "关闭"
		if entry.Enabled {
			verb = "打开"
		}
		c.state.Narrow[entry.Address-1].Status = "命令已发送：" + verb
		c.state.Narrow[entry.Address-1].Tone = "neutral"
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func specialFrequencies(mode, centerMHz int, frequenciesText string) ([]int, error) {
	if mode == 0x28 {
		return protocol.ParseFrequencyList(frequenciesText)
	}
	if mode != 0x31 && mode != 0x32 && mode != 0x33 {
		return nil, errors.New("输出类型无效")
	}
	return []int{centerMHz}, nil
}

func resolveSpecial(source, mode, centerMHz int, frequenciesText string) (int, []int, error) {
	frequencies, err := specialFrequencies(mode, centerMHz, frequenciesText)
	if err != nil {
		return 0, nil, err
	}
	selected, err := protocol.ChooseExternalSource(frequencies, source)
	if err != nil {
		return 0, nil, err
	}
	return selected, frequencies, nil
}

func (c *Controller) PreviewSpecial(request SpecialRequest) SpecialPreview {
	preview := SpecialPreview{IndependentBandwidth: request.Mode == 0x28 && request.Source == 5}
	source, frequencies, err := resolveSpecial(request.Source, request.Mode, request.CenterMHz, request.FrequenciesText)
	if err != nil {
		preview.Error = err.Error()
		preview.RouteHint = "参数提示：" + err.Error()
		return preview
	}
	preview.IndependentBandwidth = request.Mode == 0x28 && source == 5
	var route string
	if source == 5 {
		route = "功放4（6～8GHz）"
	} else {
		pa, _ := protocol.Signal6PAForFrequency(frequencies[0])
		route = []string{"", "功放1（0～1GHz）", "功放2（1～2GHz）", "功放3（2～4GHz）", "功放4（4～6GHz）"}[pa]
	}
	preview.RouteHint = fmt.Sprintf("Signal%02d 将使用%s。", source, route)
	if source == 5 {
		preview.RouteHint += "请输入实际输出频率（6000～8000 MHz）。"
	} else {
		preview.RouteHint += "启动前请关闭其他信号链路。"
	}
	return preview
}

func (c *Controller) StartSpecial(request SpecialRequest) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	source, frequencies, err := resolveSpecial(request.Source, request.Mode, request.CenterMHz, request.FrequenciesText)
	if err != nil {
		return c.reportError(err)
	}
	commands, err := protocol.ExternalCommandFrequencies(source, frequencies)
	if err != nil {
		return c.reportError(err)
	}
	var payload []byte
	var description string
	switch request.Mode {
	case 0x28:
		var bandwidths []int
		if source == 5 {
			bandwidths, err = protocol.ParseBandwidthList(request.BandwidthsText, len(frequencies))
		} else {
			bandwidths = make([]int, len(frequencies))
			for index := range bandwidths {
				bandwidths[index] = request.Bandwidth
			}
		}
		if err == nil {
			payload, err = protocol.ExternalMultifrequencyPayloadWithDuration(commands, bandwidths, request.DurationSeconds)
		}
		description = fmt.Sprintf("Signal%02d 常规多频 %vMHz", source, frequencies)
		if source == 5 {
			description += fmt.Sprintf("（下发频率%vMHz）", commands)
		}
	case 0x31, 0x32:
		payload, err = protocol.ExternalTonePayloadWithDuration(commands[0], request.OffsetKHz, request.DurationSeconds)
		modeName := "单音"
		if request.Mode == 0x32 {
			modeName = "双音"
		}
		description = fmt.Sprintf("Signal%02d %s 中心=%dMHz 频偏=%dkHz", source, modeName, frequencies[0], request.OffsetKHz)
		if source == 5 {
			description += fmt.Sprintf("（下发中心=%dMHz）", commands[0])
		}
	case 0x33:
		payload, err = protocol.ExternalGFSKPayloadWithDuration(commands[0], request.DurationSeconds)
		description = fmt.Sprintf("Signal%02d GFSK 中心=%dMHz", source, frequencies[0])
		if source == 5 {
			description += fmt.Sprintf("（下发中心=%dMHz）", commands[0])
		}
	}
	if err != nil {
		return c.reportError(err)
	}
	if request.DurationSeconds > 0 {
		description += fmt.Sprintf(" 持续=%d秒", request.DurationSeconds)
	}
	if err := c.sendCommand(source, request.Mode, payload, description); err != nil {
		return err
	}
	pa := 4
	if source == 6 {
		pa, _ = protocol.Signal6PAForFrequency(frequencies[0])
	}
	c.mu.Lock()
	c.state.Special.LastSource = source
	c.pendingSpecialStarts = append(c.pendingSpecialStarts, pendingSpecialStart{
		source: source, mode: request.Mode, pa: pa, durationSeconds: request.DurationSeconds,
	})
	c.state.Special.Status = fmt.Sprintf("当前输出：等待Signal%02d应答", source)
	c.state.Special.Tone = "warning"
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) SetAttenuation(request AttenuationRequest) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	source, _, err := resolveSpecial(request.Source, request.Mode, request.CenterMHz, request.FrequenciesText)
	if err != nil {
		return c.reportError(err)
	}
	payload, err := protocol.AttenuationPayloadDB(request.DB)
	if err != nil {
		return c.reportError(err)
	}
	return c.sendCommand(source, 0x90, payload, fmt.Sprintf("Signal%02d 衰减=%.3fdB", source, request.DB))
}

func (c *Controller) QuerySpecialPAStatus(source int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.RLock()
	active := c.state.Special.ActiveSource
	c.mu.RUnlock()
	if active == 5 || active == 6 {
		source = active
	}
	return c.querySpecialPAStatusLocked(source, false)
}

func (c *Controller) querySpecialPAStatusLocked(source int, automatic bool) error {
	if source != 5 && source != 6 {
		return c.reportError(errors.New("当前没有已知的特殊信号链路，请先启动输出或明确选择Signal05/Signal06"))
	}
	description := fmt.Sprintf("查询Signal%02d当前占用功放状态", source)
	if automatic {
		description = fmt.Sprintf("Signal%02d 启动成功后自动查询功放状态", source)
	}
	if err := c.sendCommand(source, 0x13, nil, description); err != nil {
		return err
	}
	prefix := "查询"
	if automatic {
		prefix = "自动查询"
	}
	c.mu.Lock()
	c.pendingSpecialStatus = source
	c.state.Special.PAStatus = fmt.Sprintf("功放状态：%sSignal%02d映射功放，等待应答…", prefix, source)
	c.state.Special.PATone = "warning"
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}

func (c *Controller) StopSpecial(source int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if source == 0 {
		c.mu.RLock()
		source = c.state.Special.LastSource
		c.mu.RUnlock()
	}
	if source != 5 && source != 6 {
		return c.reportError(errors.New("当前没有已知的特殊信号源，请使用恢复关闭Signal05或Signal06"))
	}
	if err := c.sendCommand(source, 0x0D, protocol.ExternalClosePayload(), fmt.Sprintf("关闭Signal%02d输出", source)); err != nil {
		return err
	}
	c.mu.Lock()
	c.state.Special.LastSource = source
	c.state.Special.Status = fmt.Sprintf("当前输出：等待关闭Signal%02d", source)
	c.state.Special.Tone = "warning"
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}
