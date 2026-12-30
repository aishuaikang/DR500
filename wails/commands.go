package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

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
	return c.BatchLegacyEnable([]int{address}, enabled)
}

func (c *Controller) BatchLegacyEnable(addresses []int, enabled bool) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	return c.sendLegacyEnableLocked(addresses, enabled, 0, "手动")
}

// Only user-initiated starts require a duration. Stop commands and the device's
// own countdown field still use zero.
func validateOutputDuration(seconds int) error {
	const minSeconds, maxSeconds = 10, 120
	if seconds < minSeconds || seconds > maxSeconds {
		return fmt.Errorf("持续时间必须为 %d～%d 秒", minSeconds, maxSeconds)
	}
	return nil
}

// StartNoiseFM uses the controller clock. The device payload has no duration field.
func (c *Controller) StartNoiseFM(addresses []int, durationSeconds int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if err := validateOutputDuration(durationSeconds); err != nil {
		return c.reportError(err)
	}
	return c.sendLegacyEnableLocked(addresses, true, durationSeconds, "手动")
}

func (c *Controller) ClosePreviousNoiseFM(addresses []int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	return c.sendLegacyEnableLocked(addresses, false, 0, "切换频段")
}

func (c *Controller) sendLegacyEnableLocked(addresses []int, enabled bool, durationSeconds int, reason string) error {
	if len(addresses) == 0 {
		return c.reportError(errors.New("请先选择至少一个普通信号源"))
	}
	entries := make([]protocol.LegacyEnableEntry, 0, len(addresses))
	names := make([]string, 0, len(addresses))
	c.mu.RLock()
	for _, channel := range addresses {
		if channel >= 1 && channel <= len(c.state.Legacy) {
			card := c.state.Legacy[channel-1]
			if card.EnableResult == "pending" && enabled {
				c.mu.RUnlock()
				return c.reportError(fmt.Errorf("Signal%02d 正在等待链路应答", channel))
			}
			if card.Closing {
				continue
			}
		}
		entries = append(entries, protocol.LegacyEnableEntry{Address: channel, Enabled: enabled})
		names = append(names, fmt.Sprintf("Signal%02d", channel))
	}
	c.mu.RUnlock()
	if len(entries) == 0 {
		return nil
	}
	payload, err := protocol.LegacyEnablePayload(entries)
	if err != nil {
		return c.reportError(err)
	}
	// 已在等待关闭的通道不会再发一次，按实际发送的通道数寻址。
	address := 0xFF
	if len(entries) == 1 {
		address = entries[0].Address
	}
	verb := reason + "关闭链路"
	if enabled {
		verb = "开启链路"
		if durationSeconds > 0 {
			verb += fmt.Sprintf(" 本机定时=%d秒", durationSeconds)
		}
	}
	if err := c.sendCommand(address, 0x21, payload, strings.Join(names, "、")+" "+verb); err != nil {
		return err
	}
	c.markLegacyEnableSent(address, entries, durationSeconds)
	return nil
}

func (c *Controller) markLegacyEnableSent(address int, entries []protocol.LegacyEnableEntry, durationSeconds int) {
	c.mu.Lock()
	connected := c.state.Connection.Phase == "connected"
	if connected {
		c.pendingLegacyEnables = append(c.pendingLegacyEnables, pendingLegacyEnable{
			address: address, entries: append([]protocol.LegacyEnableEntry(nil), entries...),
			deadline: time.Now().Add(replyTimeout), durationSeconds: durationSeconds,
		})
	}
	for _, entry := range entries {
		c.cancelOutputTimerForSourceLocked(entry.Address)
		card := &c.state.Legacy[entry.Address-1]
		card.AutoStopAt, card.EnableError = "", ""
		if entry.Enabled {
			c.state.RecentStops = nil
			card.Enabled = true
		}
		card.EnableConfirmed = false
		card.Closing = !entry.Enabled
		card.EnableResult = "pending"
		verb := "关闭链路"
		if entry.Enabled {
			verb = "开启链路"
		}
		if connected {
			card.Status = "命令已发送：" + verb
			card.Tone = "warning"
		} else {
			card.Status = "连接已断开，链路状态未知"
			card.Tone = "neutral"
		}
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
}

func (c *Controller) LegacyFrequency(address, startMHz, stopMHz int) error {
	return c.BatchLegacyFrequency([]LegacyFrequencyInput{{address, startMHz, stopMHz}})
}

func (c *Controller) LegacyFrequencyQuery(address int) error {
	return c.sendFrequency([]LegacyFrequencyInput{{Address: address}}, true)
}

func (c *Controller) sendFrequency(entries []LegacyFrequencyInput, query bool) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	address := 0xFF
	if len(entries) == 1 {
		address = entries[0].Address
	}
	var payload []byte
	var err error
	var description string
	if query {
		description = fmt.Sprintf("Signal%02d", address)
		payload, err = protocol.LegacyFrequencyQueryPayload(address)
	} else {
		values := make([]protocol.LegacyFrequencyEntry, len(entries))
		channels := make([]string, len(entries))
		for i, entry := range entries {
			values[i] = protocol.LegacyFrequencyEntry(entry)
			channels[i] = fmt.Sprintf("Signal%02d", entry.Address)
		}
		description = strings.Join(channels, "、")
		payload, err = protocol.LegacyFrequencyPayload(values)
	}
	if err != nil {
		return c.reportError(err)
	}
	c.mu.RLock()
	for _, entry := range entries {
		if _, busy := c.pendingFrequency[entry.Address]; busy {
			c.mu.RUnlock()
			return c.reportError(fmt.Errorf("Signal%02d 正在等待频段应答", entry.Address))
		}
	}
	c.mu.RUnlock()
	if err := c.sendCommand(address, 0x28, payload, description); err != nil {
		return err
	}
	c.mu.Lock()
	for _, entry := range entries {
		c.pendingFrequency[entry.Address] = pendingFrequency{
			address: address, query: query, startMHz: entry.StartMHz, stopMHz: entry.StopMHz, deadline: time.Now().Add(replyTimeout),
		}
		card := &c.state.Legacy[entry.Address-1]
		card.FrequencyResult = "pending"
		card.Status = "频段设置：等待应答"
		if query {
			card.Status = "频段查询：等待应答"
		}
		card.Tone = "warning"
	}
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}
func (c *Controller) LegacyStatusQuery(address int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	if _, ok := protocol.LegacyBands[address]; !ok {
		return c.reportError(errors.New("普通信号地址必须是1～4"))
	}
	return c.sendPAStatusQueryLocked(powerQueryRequest{
		source: address, pa: address, description: fmt.Sprintf("查询Signal%02d状态", address),
		deduplicate: true,
	})
}

func (c *Controller) BatchLegacyFrequency(entries []LegacyFrequencyInput) error {
	return c.sendFrequency(entries, false)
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

func combPayload(request SpecialRequest, source int, frequencies []int) ([]byte, error) {
	var bandwidths []int
	if source == 6 && strings.TrimSpace(request.BandwidthsText) == "" && request.Bandwidth > 0 {
		// 兼容旧版 Signal06 只传一个带宽值的请求。
		bandwidths = make([]int, len(frequencies))
		for i := range bandwidths {
			bandwidths[i] = request.Bandwidth
		}
	} else {
		var err error
		bandwidths, err = protocol.ParseBandwidthCodes(request.BandwidthsText)
		if err != nil {
			return nil, err
		}
	}
	// 先检查操作台可选档位，避免旧草稿被误提示为仅限单点。
	for i, code := range bandwidths {
		switch code {
		case 1, 2, 8, 16: // 单侧 2.5、5、20、40 MHz
		default:
			return nil, fmt.Errorf("梳状谱第 %d 行带宽档位不可用，请重新选择单侧带宽", i+1)
		}
	}
	if len(bandwidths) != len(frequencies) {
		return nil, fmt.Errorf("带宽数量必须与频点数量一致（需要%d个）", len(frequencies))
	}
	return protocol.ExternalMultifrequencyPayload(frequencies, bandwidths)
}

func (c *Controller) PreviewSpecial(request SpecialRequest) SpecialPreview {
	preview := SpecialPreview{IndependentBandwidth: request.Mode == 0x28}
	source, frequencies, err := resolveSpecial(request.Source, request.Mode, request.CenterMHz, request.FrequenciesText)
	if err == nil && request.Mode == 0x28 {
		// Signal05 的固定频移不改变频点间距和总跨度。
		_, err = combPayload(request, source, frequencies)
	}
	if err != nil {
		preview.Error = err.Error()
		preview.RouteHint = "参数提示：" + err.Error()
		return preview
	}
	var route string
	if source == 5 {
		route = "功放4（6～8GHz）"
	} else {
		pa, band, _ := protocol.Signal6RouteForFrequency(frequencies[0])
		preset := band.StartupForMode(request.Mode)
		route = fmt.Sprintf("功放%d（%d～%d MHz）", pa, band.LowMHz, band.DisplayHighMHz())
		if db, manual := c.manualSignal06(); manual {
			route += fmt.Sprintf("，启动前沿用手动衰减 %.3f dB", db)
		} else {
			route += fmt.Sprintf("，启动前自动设置衰减为 %d dB", preset.StartupAttenuationDB)
			if preset.PowerNoteW > 0 {
				route += fmt.Sprintf("，功率备注 %d W", preset.PowerNoteW)
			}
		}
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
	if err := validateOutputDuration(request.DurationSeconds); err != nil {
		return c.reportError(err)
	}
	source, frequencies, err := resolveSpecial(request.Source, request.Mode, request.CenterMHz, request.FrequenciesText)
	if err != nil {
		return c.reportError(err)
	}
	c.mu.RLock()
	_, stopping := c.pendingStops[source]
	c.mu.RUnlock()
	if stopping {
		return c.reportError(fmt.Errorf("Signal%02d 正在等待关闭应答", source))
	}
	commands, err := protocol.ExternalCommandFrequencies(source, frequencies)
	if err != nil {
		return c.reportError(err)
	}
	var payload []byte
	var description string
	switch request.Mode {
	case 0x28:
		payload, err = combPayload(request, source, commands)
		description = fmt.Sprintf("Signal%02d %vMHz", source, frequencies)
		if source == 5 {
			description += fmt.Sprintf("（下发频率%vMHz）", commands)
		}
	case 0x31, 0x32:
		modeName := "单音"
		offsetKHz := 0
		if request.Mode == 0x32 {
			modeName = "双音"
			offsetKHz = request.OffsetKHz
		}
		payload, err = protocol.ExternalTonePayload(commands[0], offsetKHz)
		description = fmt.Sprintf("Signal%02d %s 中心=%dMHz 频偏=%dkHz", source, modeName, frequencies[0], offsetKHz)
		if source == 5 {
			description += fmt.Sprintf("（下发中心=%dMHz）", commands[0])
		}
	case 0x33:
		payload, err = protocol.ExternalGFSKPayload(commands[0])
		description = fmt.Sprintf("Signal%02d GFSK 中心=%dMHz", source, frequencies[0])
		if source == 5 {
			description += fmt.Sprintf("（下发中心=%dMHz）", commands[0])
		}
	}
	if err != nil {
		return c.reportError(err)
	}
	pa := 4
	if source == 6 {
		// 频点已校验为同一功放频段。每次启动只发一次衰减，两帧共用 commandMu。
		var band protocol.SourceBand
		pa, band, err = protocol.Signal6RouteForFrequency(frequencies[0])
		if err != nil {
			return c.reportError(err)
		}
		preset := band.StartupForMode(request.Mode)
		label := fmt.Sprintf("Signal06 启动前自动衰减=%d dB", preset.StartupAttenuationDB)
		attenuation := preset.StartupAttenuationPayload()
		if db, manual := c.manualSignal06(); manual {
			attenuation, err = protocol.AttenuationPayloadDB(db)
			if err != nil {
				return c.reportError(err)
			}
			label = fmt.Sprintf("Signal06 启动前沿用手动衰减=%.3f dB", db)
		}
		if err := c.sendCommand(source, 0x90, attenuation, label); err != nil {
			return err
		}
	}
	description += fmt.Sprintf(" 本机定时=%d秒", request.DurationSeconds)
	if err := c.sendCommand(source, request.Mode, payload, description); err != nil {
		return err
	}
	c.mu.Lock()
	c.state.Special.LastSource = source
	c.state.RecentStops = nil
	c.pendingSpecialStarts = append(c.pendingSpecialStarts, pendingSpecialStart{
		source: source, mode: request.Mode, pa: pa, durationSeconds: request.DurationSeconds,
		deadline: time.Now().Add(replyTimeout),
	})
	if !c.specialProblems[source].unconfirmed {
		delete(c.specialProblems, source)
	}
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
	description := fmt.Sprintf("Signal%02d 衰减=%.3fdB", source, request.DB)
	if source == 5 {
		return c.sendSignal05Attenuation(payload, description)
	}
	return c.sendCommand(source, 0x90, payload, description)
}

func (c *Controller) QuerySpecialPAStatus(source int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	c.mu.RLock()
	active := c.state.Special.ActiveSource
	c.mu.RUnlock()
	if source == 0 {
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
	prefix := "查询"
	if automatic {
		prefix = "自动查询"
	}
	c.mu.RLock()
	pa := 0
	if source == 5 {
		pa = 4
	}
	for _, output := range c.state.Special.ActiveOutputs {
		if output.Source == source {
			pa = output.PowerAmplifier
		}
	}
	c.mu.RUnlock()
	return c.sendPAStatusQueryLocked(powerQueryRequest{
		source: source, pa: pa, description: description,
		specialStatus: fmt.Sprintf("功放状态：%sSignal%02d映射功放，等待应答…", prefix, source),
	})
}

func (c *Controller) StopSpecial(source int) error {
	c.commandMu.Lock()
	defer c.commandMu.Unlock()
	return c.stopSpecialLocked(source, false)
}

func (c *Controller) stopSpecialLocked(source int, timed bool) error {
	if source == 0 {
		c.mu.RLock()
		source = c.state.Special.LastSource
		c.mu.RUnlock()
	}
	if source != 5 && source != 6 {
		return c.reportError(errors.New("当前没有已知的特殊信号源，请使用恢复关闭Signal05或Signal06"))
	}
	c.mu.RLock()
	_, pending := c.pendingStops[source]
	c.mu.RUnlock()
	if pending {
		return nil
	}
	description := fmt.Sprintf("关闭Signal%02d输出", source)
	if timed {
		description = "本机定时到期，" + description
	}
	if err := c.sendCommand(source, 0x0D, protocol.ExternalClosePayload(), description); err != nil {
		return err
	}
	c.mu.Lock()
	c.state.Special.LastSource = source
	c.pendingStops[source] = pendingStop{deadline: time.Now().Add(replyTimeout), timed: timed}
	delete(c.specialProblems, source)
	snapshot := c.changedLocked()
	c.mu.Unlock()
	c.publish(snapshot)
	return nil
}
