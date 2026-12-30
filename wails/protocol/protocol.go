// Package protocol encodes and decodes DR500 device frames.
//
// A frame is 7E 15 ADDR FUNC ACK LEN PARAMS CHECKSUM 7F. The checksum is
// the low byte of the two's complement of every byte from 15 through PARAMS.
package protocol

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	FrameStart                   = 0x7E
	FrameFixed                   = 0x15
	FrameEnd                     = 0x7F
	MaxParamLen                  = 248
	MinFrequencyMHz              = 70
	MinNoiseBandwidthMHz         = 20
	MaxCombPoints                = 5
	MaxCombSpanMHz               = 40
	combSpanStepMHz              = 5 // Each step adds 2.5 MHz on each side of the center.
	Signal05UpconverterOffsetMHz = 5000
)

var AckText = map[byte]string{
	0x00: "成功",
	0x01: "参数错误或功能不支持",
	0x02: "长度错误",
	0x03: "设备忙或链路互锁",
	0x04: "功放开启失败",
	0x05: "控制失败",
	0x07: "设备应答超时",
	0xFF: "请求",
}

var FunctionText = map[byte]string{
	0x0A: "心跳",
	0x0B: "设备版本查询",
	0x0D: "关闭输出",
	0x13: "状态查询",
	0x21: "普通信号链路控制",
	0x24: "功放衰减值 ATT",
	0x2C: "窄带功放控制",
	0x31: "单音",
	0x32: "双音",
	0x33: "GFSK",
	0x90: "衰减设置",
}

type Band struct {
	LowMHz  int
	HighMHz int
	Label   string
}

var LegacyBands = map[int]Band{
	1: {MinFrequencyMHz, 1000, fmt.Sprintf("%d–1000 MHz", MinFrequencyMHz)},
	2: {1000, 2000, "1–2 GHz"},
	3: {2000, 4000, "2–4 GHz"},
	4: {4000, 8000, "4–8 GHz"},
}

type StartupPreset struct {
	StartupAttenuationDB int `json:"startupAttenuationDB,omitempty"`
	PowerNoteW           int `json:"powerNoteW,omitempty"` // 仅供显示，不写入设备。
}

type SourceBand struct {
	Source        int           `json:"source"`
	LowMHz        int           `json:"lowMHz"`
	HighMHz       int           `json:"highMHz"`
	StartupPreset               // 单音、双音和 GFSK 共用原来的启动衰减。
	CombPreset    StartupPreset `json:"combPreset,omitzero"`
}

// DisplayHighMHz rounds a Signal06 display edge to the next band boundary.
// HighMHz remains the last accepted integer frequency used by routing.
func (band SourceBand) DisplayHighMHz() int {
	if band.Source == 6 && band.HighMHz%1000 == 999 {
		return band.HighMHz + 1
	}
	return band.HighMHz
}

// SpecialBands is ordered by the four Signal06 routes, then Signal05.
func SpecialBands() [5]SourceBand {
	low := StartupPreset{StartupAttenuationDB: 20}
	high := StartupPreset{StartupAttenuationDB: 5}
	return [5]SourceBand{
		{6, MinFrequencyMHz, 999, low, StartupPreset{StartupAttenuationDB: 5, PowerNoteW: 110}},
		{6, 1000, 1999, low, StartupPreset{StartupAttenuationDB: 10}},
		{6, 2000, 3999, low, StartupPreset{StartupAttenuationDB: 10}},
		{6, 4000, 5999, high, StartupPreset{StartupAttenuationDB: 1}},
		{Source: 5, LowMHz: 6000, HighMHz: 8000},
	}
}

func (band SourceBand) StartupForMode(mode int) StartupPreset {
	if mode == 0x28 {
		return band.CombPreset
	}
	return band.StartupPreset
}

type Frame struct {
	Address  byte
	Function byte
	Ack      byte
	Params   []byte
	Raw      []byte
}

func (frame Frame) AckDescription() string {
	if description, ok := AckText[frame.Ack]; ok {
		return description
	}
	return fmt.Sprintf("未知状态 0x%02X", frame.Ack)
}

// 0x28 is shared by two device families. A five-byte reply can only be
// distinguished from a batch result using the outstanding query.
func FunctionName(address, function byte, query bool) string {
	if function == 0x28 {
		switch address {
		case 5, 6:
			return "梳状谱"
		case 1, 2, 3, 4, 0xFF:
			if query {
				return "噪声调频频段查询"
			}
			return "噪声调频频段设置"
		}
	}
	if description, ok := FunctionText[function]; ok {
		return description
	}
	return fmt.Sprintf("功能 0x%02X", function)
}

func (frame Frame) FunctionDescription() string {
	return FunctionName(frame.Address, frame.Function, false)
}

func (frame Frame) Hex() string {
	return Hex(frame.Raw)
}

// 串口服务器可能回显请求，只有空载荷的成功应答才表示设备在线。
func (frame Frame) IsHeartbeatReply() bool {
	return frame.Address == 0 && frame.Function == 0x0A && frame.Ack == 0 && len(frame.Params) == 0
}

func (frame Frame) DeviceVersion() (string, error) {
	if frame.Address != 0 || frame.Function != 0x0B {
		return "", fmt.Errorf("不是设备版本应答")
	}
	if frame.Ack != 0 {
		return "", fmt.Errorf("%s", frame.AckDescription())
	}
	if len(frame.Params) != 2 {
		return "", fmt.Errorf("设备版本应答必须为2字节")
	}
	return fmt.Sprintf("%d.%d", frame.Params[0], frame.Params[1]), nil
}

func Hex(data []byte) string {
	parts := make([]string, len(data))
	for index, value := range data {
		parts[index] = fmt.Sprintf("%02X", value)
	}
	return strings.Join(parts, " ")
}

type PowerAmplifierStatus struct {
	HeartbeatCount byte
	OutputEnabled  bool
	FaultFlags     byte
	TemperatureC   int
	VoltageMV      int
	CurrentMA      int
	PowerDBM       float64
	Reserved       []byte
}

func (status PowerAmplifierStatus) FaultText() string {
	faults := make([]string, 0, 4)
	if status.FaultFlags&0x01 != 0 {
		faults = append(faults, "过温")
	}
	if status.FaultFlags&0x02 != 0 {
		faults = append(faults, "驻波关断")
	}
	if status.FaultFlags&0x04 != 0 {
		faults = append(faults, "通信超时")
	}
	if unknown := status.FaultFlags &^ 0x07; unknown != 0 {
		faults = append(faults, fmt.Sprintf("未知故障位0x%02X", unknown))
	}
	if len(faults) == 0 {
		return "无"
	}
	return strings.Join(faults, "、")
}

func Checksum(data []byte) byte {
	var sum byte
	for _, value := range data {
		sum += value
	}
	return -sum
}

func checkedByte(value int, name string) (byte, error) {
	if value < 0 || value > 0xFF {
		return 0, fmt.Errorf("%s必须在0～255之间", name)
	}
	return byte(value), nil
}

func checkedU16(value int, name string) ([]byte, error) {
	if value < 0 || value > 0xFFFF {
		return nil, fmt.Errorf("%s必须在0～65535之间", name)
	}
	return []byte{byte(value >> 8), byte(value)}, nil
}

func BuildFrame(address, function int, params []byte, ack int) ([]byte, error) {
	addressByte, err := checkedByte(address, "地址")
	if err != nil {
		return nil, err
	}
	functionByte, err := checkedByte(function, "功能码")
	if err != nil {
		return nil, err
	}
	ackByte, err := checkedByte(ack, "应答标志")
	if err != nil {
		return nil, err
	}
	if len(params) > MaxParamLen {
		return nil, fmt.Errorf("参数长度不能超过%d字节", MaxParamLen)
	}

	frame := make([]byte, 0, len(params)+8)
	frame = append(frame, FrameStart, FrameFixed, addressByte, functionByte, ackByte, byte(len(params)))
	frame = append(frame, params...)
	frame = append(frame, Checksum(frame[1:]), FrameEnd)
	return frame, nil
}

func DecodeFrame(raw []byte) (Frame, error) {
	if len(raw) < 8 {
		return Frame{}, fmt.Errorf("报文长度不足")
	}
	if raw[0] != FrameStart || raw[1] != FrameFixed || raw[len(raw)-1] != FrameEnd {
		return Frame{}, fmt.Errorf("报文头尾错误")
	}
	paramLength := int(raw[5])
	if paramLength > MaxParamLen || len(raw) != paramLength+8 {
		return Frame{}, fmt.Errorf("报文参数长度不匹配")
	}
	expected := Checksum(raw[1 : 6+paramLength])
	if raw[6+paramLength] != expected {
		return Frame{}, fmt.Errorf("校验错误：收到0x%02X，应为0x%02X", raw[6+paramLength], expected)
	}
	owned := bytes.Clone(raw)
	return Frame{
		Address: owned[2], Function: owned[3], Ack: owned[4],
		Params: owned[6 : 6+paramLength], Raw: owned,
	}, nil
}

func ParsePAStatusPayload(params []byte) (PowerAmplifierStatus, error) {
	if len(params) != 20 {
		return PowerAmplifierStatus{}, fmt.Errorf("功放状态参数必须正好为20字节")
	}
	return PowerAmplifierStatus{
		HeartbeatCount: params[0],
		OutputEnabled:  params[1] == 0x01,
		FaultFlags:     params[2],
		TemperatureC:   int(int8(params[3])),
		VoltageMV:      int(params[4])<<8 | int(params[5]),
		CurrentMA:      int(params[6])<<8 | int(params[7]),
		PowerDBM:       float64(int(params[8])<<8|int(params[9])) / 10,
		Reserved:       bytes.Clone(params[10:]),
	}, nil
}

// FrameStreamParser extracts complete frames from arbitrary TCP chunks.
type FrameStreamParser struct {
	buffer []byte
}

func NewFrameStreamParser() *FrameStreamParser {
	return &FrameStreamParser{}
}

func (parser *FrameStreamParser) Reset() {
	parser.buffer = nil
}

func (parser *FrameStreamParser) Feed(data []byte) []Frame {
	parser.buffer = append(parser.buffer, data...)
	frames := make([]Frame, 0)
	for {
		start := bytes.IndexByte(parser.buffer, FrameStart)
		if start < 0 {
			parser.Reset()
			break
		}
		parser.buffer = parser.buffer[start:]
		if len(parser.buffer) < 6 {
			break
		}
		if parser.buffer[1] != FrameFixed || parser.buffer[5] > MaxParamLen {
			parser.buffer = parser.buffer[1:]
			continue
		}
		totalLength := 8 + int(parser.buffer[5])
		if len(parser.buffer) < totalLength {
			break
		}
		candidate := parser.buffer[:totalLength]
		if candidate[totalLength-1] == FrameEnd {
			frame, err := DecodeFrame(candidate)
			if err == nil {
				frames = append(frames, frame)
				parser.buffer = parser.buffer[totalLength:]
				continue
			}
		}
		parser.buffer = parser.buffer[1:]
	}
	return frames
}

func HeartbeatFrame() []byte {
	frame, _ := BuildFrame(0x00, 0x0A, nil, 0xFF)
	return frame
}

type LegacyEnableEntry struct {
	Address int
	Enabled bool
}

func LegacyEnablePayload(entries []LegacyEnableEntry) ([]byte, error) {
	if len(entries) < 1 || len(entries) > 4 {
		return nil, fmt.Errorf("普通信号控制数量必须为1～4")
	}
	data := []byte{0x02}
	seen := make(map[int]bool, len(entries))
	for _, entry := range entries {
		if _, ok := LegacyBands[entry.Address]; !ok || seen[entry.Address] {
			return nil, fmt.Errorf("普通信号地址必须是1～4且不能重复")
		}
		seen[entry.Address] = true
		enabled := byte(0)
		if entry.Enabled {
			enabled = 1
		}
		data = append(data, byte(entry.Address), enabled)
	}
	return data, nil
}

type LegacyFrequencyEntry struct {
	Address  int
	StartMHz int
	StopMHz  int
}

func LegacyFrequencyPayload(entries []LegacyFrequencyEntry) ([]byte, error) {
	if len(entries) < 1 || len(entries) > 4 {
		return nil, fmt.Errorf("频率设置数量必须为1～4")
	}
	data := []byte{0x01}
	seen := make(map[int]bool, len(entries))
	for _, entry := range entries {
		band, ok := LegacyBands[entry.Address]
		if !ok || seen[entry.Address] {
			return nil, fmt.Errorf("普通信号地址必须是1～4且不能重复")
		}
		if entry.StartMHz < band.LowMHz || entry.StartMHz > entry.StopMHz || entry.StopMHz > band.HighMHz {
			return nil, fmt.Errorf("Signal%02d频率必须在%d～%dMHz内，且起始频率不能大于截止频率", entry.Address, band.LowMHz, band.HighMHz)
		}
		if width := entry.StopMHz - entry.StartMHz; width < MinNoiseBandwidthMHz {
			return nil, fmt.Errorf("Signal%02d 噪声调频带宽至少 %d MHz，当前为 %d MHz", entry.Address, MinNoiseBandwidthMHz, width)
		}
		seen[entry.Address] = true
		data = append(data, byte(entry.Address), byte(entry.StartMHz>>8), byte(entry.StartMHz), byte(entry.StopMHz>>8), byte(entry.StopMHz))
	}
	return data, nil
}

func LegacyFrequencyQueryPayload(address int) ([]byte, error) {
	if _, ok := LegacyBands[address]; !ok {
		return nil, fmt.Errorf("普通信号地址必须是1～4")
	}
	return []byte{0, byte(address), 0, 0, 0, 0}, nil
}

type NarrowbandEntry struct {
	Address int
	Enabled bool
}

func NarrowbandPayload(entries []NarrowbandEntry) ([]byte, error) {
	if len(entries) < 1 || len(entries) > 2 {
		return nil, fmt.Errorf("窄带控制数量必须为1～2")
	}
	data := []byte{0x01, byte(len(entries))}
	seen := make(map[int]bool, len(entries))
	for _, entry := range entries {
		if entry.Address != 1 && entry.Address != 2 || seen[entry.Address] {
			return nil, fmt.Errorf("窄带地址必须是1或2且不能重复")
		}
		seen[entry.Address] = true
		enabled := byte(0)
		if entry.Enabled {
			enabled = 1
		}
		data = append(data, byte(entry.Address), enabled)
	}
	return data, nil
}

// Signal6RouteForFrequency resolves the amplifier and its startup preset together.
func Signal6RouteForFrequency(frequencyMHz int) (int, SourceBand, error) {
	for index, band := range SpecialBands() {
		if band.Source == 6 && frequencyMHz >= band.LowMHz && frequencyMHz <= band.HighMHz {
			return index + 1, band, nil
		}
	}
	return 0, SourceBand{}, fmt.Errorf("Signal06频率必须满足%d～5999MHz", MinFrequencyMHz)
}

func Signal6PAForFrequency(frequencyMHz int) (int, error) {
	pa, _, err := Signal6RouteForFrequency(frequencyMHz)
	return pa, err
}

func ValidateExternalFrequencies(source int, frequenciesMHz []int) error {
	if source != 5 && source != 6 {
		return fmt.Errorf("特殊信号源只能选择Signal05或Signal06")
	}
	if len(frequenciesMHz) == 0 {
		return fmt.Errorf("至少需要一个频点")
	}
	if source == 5 {
		for _, frequency := range frequenciesMHz {
			if frequency < 6000 || frequency > 8000 {
				return fmt.Errorf("Signal05频率范围为6000～8000MHz")
			}
		}
		return nil
	}
	firstRoute := 0
	for _, frequency := range frequenciesMHz {
		route, err := Signal6PAForFrequency(frequency)
		if err != nil {
			return err
		}
		if firstRoute == 0 {
			firstRoute = route
		} else if route != firstRoute {
			return fmt.Errorf("Signal06多频输出的所有频点必须位于同一个功放频段")
		}
	}
	return nil
}

func ExternalCommandFrequencies(source int, frequenciesMHz []int) ([]int, error) {
	if err := ValidateExternalFrequencies(source, frequenciesMHz); err != nil {
		return nil, err
	}
	commandFrequencies := make([]int, len(frequenciesMHz))
	copy(commandFrequencies, frequenciesMHz)
	if source == 5 {
		for index := range commandFrequencies {
			commandFrequencies[index] -= Signal05UpconverterOffsetMHz
		}
	}
	return commandFrequencies, nil
}

func ChooseExternalSource(frequenciesMHz []int, preferred int) (int, error) {
	if len(frequenciesMHz) == 0 {
		return 0, fmt.Errorf("至少需要一个频点")
	}
	if preferred == 5 || preferred == 6 {
		return preferred, ValidateExternalFrequencies(preferred, frequenciesMHz)
	}
	if preferred != 0 {
		return 0, fmt.Errorf("信号源选择无效")
	}
	allSignal05 := true
	allSignal06 := true
	for _, frequency := range frequenciesMHz {
		if frequency < MinFrequencyMHz || frequency > 8000 {
			return 0, fmt.Errorf("频点必须在%d～8000MHz内", MinFrequencyMHz)
		}
		allSignal05 = allSignal05 && frequency >= 6000
		allSignal06 = allSignal06 && frequency < 6000
	}
	if allSignal05 {
		return 5, nil
	}
	if allSignal06 {
		return 6, ValidateExternalFrequencies(6, frequenciesMHz)
	}
	return 0, fmt.Errorf("自动选择时频点不能跨越Signal05/Signal06的6000MHz边界")
}

func validateCombBandwidths(bandwidths []int, pointCount int) error {
	widest := 0
	for _, value := range bandwidths {
		if value < 0 || value > 255 {
			return fmt.Errorf("每个带宽协议值必须在0～255之间")
		}
		widest = max(widest, value)
	}
	span := widest * combSpanStepMHz
	if pointCount > 1 && span >= MaxCombSpanMHz {
		return fmt.Errorf("梳状谱选择 %g MHz 时只能设置一个频点", float64(span)/2)
	}
	return nil
}

func validateCombRanges(frequenciesMHz, bandwidths []int) error {
	// Only multi-point combs have a combined span limit.
	if len(frequenciesMHz) < 2 {
		return nil
	}
	// In half-MHz units, the radius equals the full width in MHz.
	bounds := func(i int) (int, int) {
		center, width := 2*frequenciesMHz[i], combSpanStepMHz*bandwidths[i]
		return center - width, center + width
	}
	left, right := bounds(0)
	for i := range frequenciesMHz {
		low, high := bounds(i)
		left, right = min(left, low), max(right, high)
		for j := i + 1; j < len(frequenciesMHz); j++ {
			otherLow, otherHigh := bounds(j)
			if max(low, otherLow) < min(high, otherHigh) {
				return fmt.Errorf("梳状谱第 %d、%d 行频点范围重叠", i+1, j+1)
			}
		}
	}
	if span := right - left; span > 2*MaxCombSpanMHz {
		return fmt.Errorf("梳状谱总跨度不能超过 %d MHz，当前为 %g MHz", MaxCombSpanMHz, float64(span)/2)
	}
	return nil
}

// ExternalMultifrequencyPayload accepts one bandwidth value per frequency.
func ExternalMultifrequencyPayload(frequenciesMHz, bandwidths []int) ([]byte, error) {
	return ExternalMultifrequencyPayloadWithDuration(frequenciesMHz, bandwidths, 0)
}

func ExternalMultifrequencyPayloadWithDuration(frequenciesMHz, bandwidths []int, durationSeconds int) ([]byte, error) {
	duration, err := checkedByte(durationSeconds, "持续时间")
	if err != nil {
		return nil, err
	}
	if len(frequenciesMHz) < 1 || len(frequenciesMHz) > MaxCombPoints {
		return nil, fmt.Errorf("梳状谱频点数量必须为1～%d", MaxCombPoints)
	}
	if len(bandwidths) != len(frequenciesMHz) {
		return nil, fmt.Errorf("每个频点必须有对应带宽")
	}
	if err := validateCombBandwidths(bandwidths, len(frequenciesMHz)); err != nil {
		return nil, err
	}
	data := []byte{0x01, duration, byte(len(frequenciesMHz))}
	for index, frequency := range frequenciesMHz {
		encoded, err := checkedU16(frequency, "频率")
		if err != nil {
			return nil, err
		}
		data = append(data, encoded...)
		data = append(data, byte(bandwidths[index]))
	}
	if err := validateCombRanges(frequenciesMHz, bandwidths); err != nil {
		return nil, err
	}
	if len(data) > MaxParamLen {
		return nil, fmt.Errorf("梳状谱参数过长")
	}
	return data, nil
}

func ExternalTonePayload(centerMHz, offsetKHz int) ([]byte, error) {
	return ExternalTonePayloadWithDuration(centerMHz, offsetKHz, 0)
}

func ExternalTonePayloadWithDuration(centerMHz, offsetKHz, durationSeconds int) ([]byte, error) {
	duration, err := checkedByte(durationSeconds, "持续时间")
	if err != nil {
		return nil, err
	}
	if offsetKHz < 0 || offsetKHz > 20000 {
		return nil, fmt.Errorf("频偏必须在0～20000kHz之间")
	}
	center, err := checkedU16(centerMHz, "中心频率")
	if err != nil {
		return nil, err
	}
	offset, _ := checkedU16(offsetKHz, "频偏")
	return []byte{duration, center[0], center[1], offset[0], offset[1]}, nil
}

func ExternalGFSKPayload(centerMHz int) ([]byte, error) {
	return ExternalGFSKPayloadWithDuration(centerMHz, 0)
}

func ExternalGFSKPayloadWithDuration(centerMHz, durationSeconds int) ([]byte, error) {
	duration, err := checkedByte(durationSeconds, "持续时间")
	if err != nil {
		return nil, err
	}
	center, err := checkedU16(centerMHz, "中心频率")
	if err != nil {
		return nil, err
	}
	return []byte{duration, center[0], center[1]}, nil
}

func ExternalClosePayload() []byte {
	return []byte{0x01, 0x00}
}

// StartupAttenuationPayload encodes the waveform preset independently of the
// 10–40 dB manual range. Signal05 has no startup preset.
func (preset StartupPreset) StartupAttenuationPayload() []byte {
	if preset.StartupAttenuationDB == 0 {
		return nil
	}
	return encodeAttenuationDB(float64(preset.StartupAttenuationDB))
}

func AttenuationPayloadDB(dbValue float64) ([]byte, error) {
	if !(dbValue >= 10 && dbValue <= 40) {
		return nil, fmt.Errorf("衰减值必须在10～40dB之间")
	}
	return encodeAttenuationDB(dbValue), nil
}

func encodeAttenuationDB(dbValue float64) []byte {
	scaled := uint32(math.RoundToEven(dbValue * 1000))
	return []byte{byte(scaled >> 24), byte(scaled >> 16), byte(scaled >> 8), byte(scaled)}
}

func splitList(text string) []string {
	normalized := strings.NewReplacer(",", " ", "，", " ", ";", " ", "；", " ").Replace(text)
	return strings.Fields(normalized)
}

func ParseFrequencyList(text string) ([]int, error) {
	parts := splitList(text)
	if len(parts) == 0 {
		return nil, fmt.Errorf("请输入至少一个频点")
	}
	if len(parts) > MaxCombPoints {
		return nil, fmt.Errorf("梳状谱最多 %d 个频点", MaxCombPoints)
	}
	frequencies := make([]int, len(parts))
	for index, part := range parts {
		value, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("频点须为整数 MHz，用逗号或空格分隔")
		}
		frequencies[index] = value
	}
	return frequencies, nil
}

// ParseBandwidthCodes splits raw operator input before applying preset or span rules.
func ParseBandwidthCodes(text string) ([]int, error) {
	parts := splitList(text)
	bandwidths := make([]int, len(parts))
	for index, part := range parts {
		value, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("带宽须为整数协议值，用逗号或空格分隔")
		}
		bandwidths[index] = value
	}
	return bandwidths, nil
}

func ParseBandwidthList(text string, expectedCount int) ([]int, error) {
	bandwidths, err := ParseBandwidthCodes(text)
	if err != nil {
		return nil, err
	}
	if err := validateCombBandwidths(bandwidths, expectedCount); err != nil {
		return nil, err
	}
	if len(bandwidths) != expectedCount {
		return nil, fmt.Errorf("带宽数量必须与频点数量一致（需要%d个）", expectedCount)
	}
	return bandwidths, nil
}
