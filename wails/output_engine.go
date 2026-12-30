package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"dr500/protocol"
)

const outputSettleTime = 500 * time.Millisecond

var ErrOutputUnconfirmed = errors.New("设备状态未确认")

type OutputRequest struct {
	Kind            string                 `json:"kind"`
	Name            string                 `json:"name"`
	Waveform        int                    `json:"waveform"`
	Source          int                    `json:"source"`
	CenterMHz       int                    `json:"centerMHz"`
	OffsetKHz       int                    `json:"offsetKHz"`
	DurationSeconds int                    `json:"durationSeconds"`
	NarrowChannels  []int                  `json:"narrowChannels"`
	Noise           []LegacyFrequencyInput `json:"noise"`
	FrequenciesText string                 `json:"frequenciesText"`
	BandwidthsText  string                 `json:"bandwidthsText"`
}

type OutputTargets struct {
	Legacy  []int `json:"legacy"`
	Narrow  []int `json:"narrow"`
	Special []int `json:"special"`
}

func (targets OutputTargets) Empty() bool {
	return len(targets.Legacy)+len(targets.Narrow)+len(targets.Special) == 0
}

type OutputPlan struct {
	Label           string                 `json:"label"`
	Waveform        int                    `json:"waveform"`
	DurationSeconds int                    `json:"durationSeconds"`
	NarrowChannels  []int                  `json:"narrowChannels"`
	Noise           []LegacyFrequencyInput `json:"noise"`
	Special         *SpecialRequest        `json:"special"`
	Targets         OutputTargets          `json:"targets"`
}

// PlanOutput validates a complete request without touching a device or GUI draft.
func PlanOutput(request OutputRequest) (OutputPlan, error) {
	plan := OutputPlan{
		DurationSeconds: request.DurationSeconds,
		NarrowChannels:  append([]int{}, request.NarrowChannels...),
		Noise:           []LegacyFrequencyInput{},
		Targets:         emptyOutputTargets(),
	}
	if err := validateOutputDuration(request.DurationSeconds); err != nil {
		return plan, err
	}
	if request.NarrowChannels == nil {
		return plan, errors.New("请明确提交窄带通道列表，未选择时使用空列表")
	}
	if err := validateEngineChannels(plan.NarrowChannels, 1, 2); err != nil {
		return plan, fmt.Errorf("窄带通道无效：%w", err)
	}
	slices.Sort(plan.NarrowChannels)
	plan.Targets.Narrow = append([]int{}, plan.NarrowChannels...)

	switch request.Kind {
	case "narrow":
		if request.Waveform != 0 || request.Name != "" {
			return plan, errors.New("仅窄带输出不能同时选择波形或防御模式")
		}
		if len(plan.NarrowChannels) == 0 {
			return plan, errors.New("请至少选择一路窄带通道")
		}
		plan.Label = "窄带"
		return plan, nil
	case "defense":
		if request.Waveform != 0 {
			return plan, errors.New("波形与防御模式必须互斥选择")
		}
		return planDefenseOutput(request, plan)
	case "waveform":
		if request.Name != "" {
			return plan, errors.New("波形与防御模式必须互斥选择")
		}
		plan.Waveform = request.Waveform
		plan.Label = engineWaveformLabel(request.Waveform)
		if plan.Label == "" {
			return plan, errors.New("波形类型无效")
		}
	default:
		return plan, errors.New("输出类型必须为 waveform、defense 或 narrow")
	}

	if plan.Waveform == 0x34 {
		plan.Noise = append([]LegacyFrequencyInput{}, request.Noise...)
		if err := validateEngineNoise(plan.Noise); err != nil {
			return plan, err
		}
		for _, entry := range plan.Noise {
			plan.Targets.Legacy = append(plan.Targets.Legacy, entry.Address)
		}
		return plan, nil
	}
	return planSpecialOutput(request, plan)
}

func planDefenseOutput(request OutputRequest, plan OutputPlan) (OutputPlan, error) {
	if request.Name == "comb" {
		plan.Label, plan.Waveform = "梳状防御", 0x28
		return planSpecialOutput(request, plan)
	}
	if len(request.Noise) != 0 || request.Source != 0 {
		return plan, errors.New("防御模式的信号源与固定频段不可手动覆盖")
	}
	switch request.Name {
	case "aimed":
		plan.Label = "定频瞄准防御"
	case "barrage":
		plan.Label = "宽带拦阻防御"
	case "sweep":
		plan.Label = "扫频防御"
	default:
		return plan, errors.New("防御模式无效")
	}
	plan.Waveform = 0x34
	plan.Noise = []LegacyFrequencyInput{
		{Address: 1, StartMHz: 860, StopMHz: 915},
		{Address: 2, StartMHz: 1550, StopMHz: 1650},
		{Address: 3, StartMHz: 2400, StopMHz: 2485},
		{Address: 4, StartMHz: 5725, StopMHz: 5850},
	}
	if request.Name == "aimed" {
		found := false
		// Shared noise-band endpoints belong to the next source, preserving
		// the aimed-defense routing used before the upper bounds were extended.
		for index := len(plan.Noise) - 1; index >= 0; index-- {
			entry := plan.Noise[index]
			band := protocol.LegacyBands[entry.Address]
			if request.CenterMHz < band.LowMHz || request.CenterMHz > band.HighMHz {
				continue
			}
			startMHz := max(band.LowMHz, min(request.CenterMHz-40, band.HighMHz-80))
			plan.Noise[index].StartMHz = startMHz
			plan.Noise[index].StopMHz = startMHz + 80
			found = true
			break
		}
		if !found {
			return plan, fmt.Errorf("中心频点必须在 %d～8000 MHz 内", protocol.MinFrequencyMHz)
		}
	}
	for _, entry := range plan.Noise {
		plan.Targets.Legacy = append(plan.Targets.Legacy, entry.Address)
	}
	return plan, nil
}

func planSpecialOutput(request OutputRequest, plan OutputPlan) (OutputPlan, error) {
	source, frequencies, err := resolveSpecial(
		request.Source,
		plan.Waveform,
		request.CenterMHz,
		request.FrequenciesText,
	)
	if err != nil {
		return plan, err
	}
	commands, err := protocol.ExternalCommandFrequencies(source, frequencies)
	if err != nil {
		return plan, err
	}
	special := SpecialRequest{
		Source: source, Mode: plan.Waveform, DurationSeconds: plan.DurationSeconds,
		CenterMHz: request.CenterMHz, OffsetKHz: request.OffsetKHz,
		FrequenciesText: request.FrequenciesText, BandwidthsText: request.BandwidthsText,
	}
	switch plan.Waveform {
	case 0x28:
		_, err = combPayload(special, source, commands)
	case 0x31:
		special.OffsetKHz = 0
		_, err = protocol.ExternalTonePayload(commands[0], 0)
	case 0x32:
		_, err = protocol.ExternalTonePayload(commands[0], request.OffsetKHz)
	case 0x33:
		special.OffsetKHz = 0
		_, err = protocol.ExternalGFSKPayload(commands[0])
	default:
		err = errors.New("输出类型无效")
	}
	if err != nil {
		return plan, err
	}
	plan.Special = &special
	plan.Targets.Special = append(plan.Targets.Special, source)
	return plan, nil
}

func validateEngineNoise(entries []LegacyFrequencyInput) error {
	values := make([]protocol.LegacyFrequencyEntry, len(entries))
	for index, entry := range entries {
		values[index] = protocol.LegacyFrequencyEntry(entry)
	}
	_, err := protocol.LegacyFrequencyPayload(values)
	return err
}

func engineWaveformLabel(waveform int) string {
	switch waveform {
	case 0x28:
		return "梳状谱"
	case 0x31:
		return "单音"
	case 0x32:
		return "双音"
	case 0x33:
		return "GFSK"
	case 0x34:
		return "噪声调频"
	default:
		return ""
	}
}

type engineStartup struct {
	cancel  context.CancelFunc
	done    chan struct{}
	targets OutputTargets
}

type OutputEngine struct {
	controller *Controller
	mu         sync.Mutex
	stopGate   chan struct{}
	startup    *engineStartup
	stopping   bool
}

func NewOutputEngine(controller *Controller) *OutputEngine {
	return &OutputEngine{controller: controller, stopGate: make(chan struct{}, 1)}
}

// Start returns only after every requested output is confirmed. The caller must
// persist the plan's possible targets before calling Start.
func (engine *OutputEngine) Start(ctx context.Context, plan OutputPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateEnginePlan(plan); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	startup := &engineStartup{
		cancel: cancel, done: make(chan struct{}),
		targets: mergeEngineTargets(emptyOutputTargets(), plan.Targets),
	}
	engine.mu.Lock()
	if engine.startup != nil || engine.stopping {
		engine.mu.Unlock()
		cancel()
		return errors.New("输出流程正在执行")
	}
	engine.startup = startup
	engine.mu.Unlock()
	defer func() {
		cancel()
		engine.mu.Lock()
		engine.startup = nil
		close(startup.done)
		engine.mu.Unlock()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := engine.controller.BeginOutputStartup(); err != nil {
		return err
	}
	defer engine.controller.EndOutputStartup()
	engine.invalidatePriorCloseConfirmations(plan.Targets)
	engine.controller.mu.RLock()
	session := engine.controller.active
	engine.controller.mu.RUnlock()
	if session == nil {
		return fmt.Errorf("%w：设备连接已断开", ErrOutputUnconfirmed)
	}
	deadline, err := engine.startSequence(ctx, session, plan)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil || deadline == "" {
		return err
	}
	return engine.rollbackNarrow(
		ctx,
		session,
		deadline,
		err,
	)
}

func validateEnginePlan(plan OutputPlan) error {
	if err := validateOutputDuration(plan.DurationSeconds); err != nil {
		return err
	}
	if err := validateEngineChannels(plan.NarrowChannels, 1, 2); err != nil {
		return err
	}
	if err := validateEngineTargets(plan.Targets); err != nil {
		return err
	}
	expectedTargets := emptyOutputTargets()
	expectedTargets.Narrow = append(expectedTargets.Narrow, plan.NarrowChannels...)
	for _, entry := range plan.Noise {
		expectedTargets.Legacy = append(expectedTargets.Legacy, entry.Address)
	}
	if plan.Special != nil {
		expectedTargets.Special = append(expectedTargets.Special, plan.Special.Source)
	}
	actual := mergeEngineTargets(emptyOutputTargets(), plan.Targets)
	expected := mergeEngineTargets(emptyOutputTargets(), expectedTargets)
	legacyMatches := slices.Equal(actual.Legacy, expected.Legacy)
	narrowMatches := slices.Equal(actual.Narrow, expected.Narrow)
	specialMatches := slices.Equal(actual.Special, expected.Special)
	targetsMatch := legacyMatches && narrowMatches && specialMatches
	if !targetsMatch {
		return errors.New("输出计划与持久化关闭目标不一致")
	}
	hasNoise := len(plan.Noise) > 0
	hasSpecial := plan.Special != nil
	if hasNoise && hasSpecial {
		return errors.New("一次输出不能同时选择噪声调频和特殊波形")
	}
	if !hasNoise && !hasSpecial && len(plan.NarrowChannels) == 0 {
		return errors.New("输出计划没有通道")
	}
	if hasNoise {
		return validateEngineNoise(plan.Noise)
	}
	if hasSpecial {
		if plan.Special.DurationSeconds != plan.DurationSeconds || plan.Special.Mode != plan.Waveform {
			return errors.New("输出计划的特殊波形参数不一致")
		}
		_, err := PlanOutput(OutputRequest{
			Kind: "waveform", Waveform: plan.Special.Mode, Source: plan.Special.Source,
			DurationSeconds: plan.DurationSeconds, NarrowChannels: append([]int{}, plan.NarrowChannels...),
			CenterMHz: plan.Special.CenterMHz, OffsetKHz: plan.Special.OffsetKHz,
			FrequenciesText: plan.Special.FrequenciesText, BandwidthsText: plan.Special.BandwidthsText,
		})
		return err
	}
	return nil
}

// A previous OFF reply does not confirm the result of a new attempt. Clear it
// before the first write, including writes which return an ambiguous error.
func (engine *OutputEngine) invalidatePriorCloseConfirmations(targets OutputTargets) {
	engine.controller.commandMu.Lock()
	defer engine.controller.commandMu.Unlock()
	engine.controller.mu.Lock()
	names := []string{}
	for _, address := range targets.Legacy {
		card := &engine.controller.state.Legacy[address-1]
		card.EnableConfirmed, card.EnableResult, card.EnableError = false, "", ""
		names = append(names, fmt.Sprintf("Signal%02d", address))
	}
	for _, address := range targets.Narrow {
		engine.controller.state.Narrow[address-1].Confirmed = false
		names = append(names, fmt.Sprintf("PA%d", address))
	}
	for _, source := range targets.Special {
		names = append(names, fmt.Sprintf("Signal%02d", source))
	}
	engine.controller.state.RecentStops = slices.DeleteFunc(
		engine.controller.state.RecentStops,
		func(name string) bool { return slices.Contains(names, name) },
	)
	snapshot := engine.controller.changedLocked()
	engine.controller.mu.Unlock()
	engine.controller.publish(snapshot)
}

func (engine *OutputEngine) startSequence(
	ctx context.Context,
	session *connectionSession,
	plan OutputPlan,
) (string, error) {
	narrowDeadline := ""
	if len(plan.NarrowChannels) > 0 {
		if err := engine.controller.SetOutputNarrowband(plan.NarrowChannels, plan.DurationSeconds); err != nil {
			return narrowDeadline, err
		}
		var confirmed Snapshot
		err := engine.waitFor(
			ctx,
			session,
			func(state Snapshot) (bool, error) {
				ready, err := engine.narrowReady(state, plan.NarrowChannels)
				if ready {
					confirmed = state
				}
				return ready, err
			},
			"窄带开启应答超时",
		)
		if err != nil {
			return narrowDeadline, err
		}
		for _, channel := range confirmed.Narrow {
			if channel.Address == plan.NarrowChannels[0] {
				narrowDeadline = channel.AutoStopAt
				break
			}
		}
		if len(plan.Noise) == 0 && plan.Special == nil {
			return narrowDeadline, nil
		}
		if err := engine.settle(ctx, session, func(state Snapshot) error {
			return engine.requireNarrowReady(state, plan.NarrowChannels)
		}); err != nil {
			return narrowDeadline, err
		}
	}
	if len(plan.Noise) > 0 {
		return narrowDeadline, engine.startNoise(ctx, session, plan)
	}
	if plan.Special == nil {
		return narrowDeadline, nil
	}
	state, err := engine.sessionSnapshot(ctx, session)
	if err != nil {
		return narrowDeadline, err
	}
	if err := engine.requireNarrowReady(state, plan.NarrowChannels); err != nil {
		return narrowDeadline, err
	}
	if err := engine.controller.StartSpecial(*plan.Special); err != nil {
		return narrowDeadline, err
	}
	err = engine.waitFor(
		ctx,
		session,
		func(state Snapshot) (bool, error) {
			if err := engine.requireNarrowReady(state, plan.NarrowChannels); err != nil {
				return false, err
			}
			return engine.specialReady(state, plan.Special.Source)
		},
		"特殊波形开启应答超时",
	)
	return narrowDeadline, err
}

func (engine *OutputEngine) startNoise(ctx context.Context, session *connectionSession, plan OutputPlan) error {
	if _, err := engine.sessionSnapshot(ctx, session); err != nil {
		return err
	}
	if err := engine.controller.BatchLegacyFrequency(plan.Noise); err != nil {
		return err
	}
	check := func(state Snapshot) (bool, error) {
		if err := engine.requireNarrowReady(state, plan.NarrowChannels); err != nil {
			return false, err
		}
		all := true
		for _, entry := range plan.Noise {
			card := state.Legacy[entry.Address-1]
			if card.FrequencyResult == "error" {
				return false, fmt.Errorf("Signal%02d %s，未开启噪声调频", entry.Address, card.Status)
			}
			all = all && card.FrequencyResult == "success"
		}
		return all, nil
	}
	if err := engine.waitFor(
		ctx,
		session,
		check,
		"频段设置应答超时，未开启噪声调频",
	); err != nil {
		return err
	}
	if err := engine.settle(ctx, session, func(state Snapshot) error {
		if err := engine.requireNarrowReady(state, plan.NarrowChannels); err != nil {
			return err
		}
		for _, entry := range plan.Noise {
			card := state.Legacy[entry.Address-1]
			changedFrequency := card.StartMHz != entry.StartMHz || card.StopMHz != entry.StopMHz
			changingOutput := card.Closing || card.EnableResult == "pending"
			if changedFrequency || changingOutput || card.FrequencyResult != "success" {
				return errors.New("等待期间通道状态已变化，未开启噪声调频")
			}
		}
		return nil
	}); err != nil {
		return err
	}
	addresses := make([]int, 0, len(plan.Noise))
	for _, entry := range plan.Noise {
		addresses = append(addresses, entry.Address)
	}
	if err := engine.controller.StartNoiseFM(addresses, plan.DurationSeconds); err != nil {
		return err
	}
	return engine.waitFor(
		ctx,
		session,
		func(state Snapshot) (bool, error) {
			if err := engine.requireNarrowReady(state, plan.NarrowChannels); err != nil {
				return false, err
			}
			all := true
			for _, address := range addresses {
				card := state.Legacy[address-1]
				if card.EnableResult == "error" || card.Closing {
					return false, fmt.Errorf(
						"%w：Signal%02d %s",
						ErrOutputUnconfirmed,
						address,
						card.Status,
					)
				}
				all = all && card.Enabled && card.EnableConfirmed && card.EnableResult == "success"
			}
			return all, nil
		},
		"噪声调频开启应答超时",
	)
}

func (engine *OutputEngine) narrowReady(state Snapshot, addresses []int) (bool, error) {
	all := true
	for _, address := range addresses {
		channel := state.Narrow[address-1]
		if channel.Pending && !channel.Closing {
			all = false
			continue
		}
		expired := false
		if channel.AutoStopAt != "" {
			deadline, err := time.Parse(time.RFC3339Nano, channel.AutoStopAt)
			expired = err != nil || !time.Now().Before(deadline)
		}
		confirmedOn := channel.Enabled && channel.Confirmed
		stoppingOrExpired := channel.Closing || expired
		if !confirmedOn || stoppingOrExpired {
			return false, fmt.Errorf(
				"%w：PA%d %s，已取消后续启动",
				ErrOutputUnconfirmed,
				address,
				channel.Status,
			)
		}
	}
	return all, nil
}

func (engine *OutputEngine) specialReady(state Snapshot, source int) (bool, error) {
	if slices.Contains(state.Special.PendingStops, source) || slices.Contains(state.Special.Unconfirmed, source) {
		return false, fmt.Errorf(
			"%w：Signal%02d %s",
			ErrOutputUnconfirmed,
			source,
			state.Special.Status,
		)
	}
	if slices.Contains(state.Special.PendingStarts, source) {
		return false, nil
	}
	for _, output := range state.Special.ActiveOutputs {
		if output.Source == source {
			return true, nil
		}
	}
	return false, fmt.Errorf(
		"%w：Signal%02d 未获得开启确认，%s",
		ErrOutputUnconfirmed,
		source,
		state.Special.Status,
	)
}

func (engine *OutputEngine) requireNarrowReady(state Snapshot, addresses []int) error {
	ready, err := engine.narrowReady(state, addresses)
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("%w：窄带通道状态发生变化，已取消后续启动", ErrOutputUnconfirmed)
	}
	return nil
}

func (engine *OutputEngine) rollbackNarrow(
	ctx context.Context,
	session *connectionSession,
	deadline string,
	cause error,
) error {
	state, err := engine.sessionSnapshot(ctx, session)
	if err != nil {
		return cause
	}
	addresses := []int{}
	for _, channel := range state.Narrow {
		if channel.Enabled && channel.Confirmed && channel.AutoStopAt == deadline {
			addresses = append(addresses, channel.Address)
		}
	}
	requested, err := engine.controller.RollbackStartupNarrowband(deadline)
	if err != nil {
		return fmt.Errorf("%w；窄带关闭未确认：%v", cause, err)
	}
	if !requested {
		return cause
	}
	err = engine.waitFor(
		ctx,
		session,
		func(state Snapshot) (bool, error) {
			for _, address := range addresses {
				channel := state.Narrow[address-1]
				if channel.Pending {
					return false, nil
				}
				if channel.Enabled || !channel.Confirmed {
					return false, fmt.Errorf(
						"%w：PA%d %s",
						ErrOutputUnconfirmed,
						channel.Address,
						channel.Status,
					)
				}
			}
			return true, nil
		},
		"窄带关闭应答超时",
	)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w；窄带关闭未确认：%v", cause, err)
	}
	return fmt.Errorf("%w；本次窄带已关闭", cause)
}

func (engine *OutputEngine) sessionSnapshot(ctx context.Context, session *connectionSession) (Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	engine.controller.mu.RLock()
	defer engine.controller.mu.RUnlock()
	if engine.controller.active != session || engine.controller.state.Connection.Phase != "connected" {
		return Snapshot{}, fmt.Errorf("%w：设备连接已断开", ErrOutputUnconfirmed)
	}
	return engine.controller.snapshotLocked(), nil
}

func (engine *OutputEngine) waitFor(
	ctx context.Context,
	session *connectionSession,
	check func(Snapshot) (bool, error),
	timeoutMessage string,
) error {
	timer := time.NewTimer(replyTimeout)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, err := engine.sessionSnapshot(ctx, session)
		if err != nil {
			return err
		}
		ready, err := check(state)
		if err != nil || ready {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return fmt.Errorf("%w：%s", ErrOutputUnconfirmed, timeoutMessage)
		case <-ticker.C:
		}
	}
}

func (engine *OutputEngine) settle(
	ctx context.Context,
	session *connectionSession,
	check func(Snapshot) error,
) error {
	timer := time.NewTimer(outputSettleTime)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, err := engine.sessionSnapshot(ctx, session)
		if err != nil {
			return err
		}
		if err := check(state); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			// Recheck after the delay so a concurrent stop cannot authorize a start.
			state, err := engine.sessionSnapshot(ctx, session)
			if err != nil {
				return err
			}
			return check(state)
		case <-ticker.C:
		}
	}
}

// Stop cancels the startup before taking its final target set. It deliberately
// does not treat a successful socket write as a successful close.
func (engine *OutputEngine) Stop(ctx context.Context, targets OutputTargets) error {
	select {
	case engine.stopGate <- struct{}{}:
		defer func() { <-engine.stopGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	engine.mu.Lock()
	engine.stopping = true
	startup := engine.startup
	if startup != nil {
		startup.cancel()
	}
	engine.mu.Unlock()
	defer func() {
		engine.mu.Lock()
		engine.stopping = false
		engine.mu.Unlock()
	}()
	if startup != nil {
		select {
		case <-startup.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := validateEngineTargets(targets); err != nil {
		return err
	}
	if startup != nil {
		targets = mergeEngineTargets(targets, startup.targets)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	targets = engine.trackStopTargets(targets)
	if targets.Empty() {
		return nil
	}
	engine.controller.mu.RLock()
	session := engine.controller.active
	connected := session != nil && engine.controller.state.Connection.Phase == "connected"
	engine.controller.mu.RUnlock()
	if !connected {
		return fmt.Errorf("%w：设备未连接，关闭目标已保留", ErrOutputUnconfirmed)
	}
	if err := engine.sendStops(ctx, targets); err != nil {
		return err
	}
	return engine.waitFor(
		ctx,
		session,
		func(state Snapshot) (bool, error) {
			return engine.targetsClosed(state, targets)
		},
		"关闭应答超时",
	)
}

func (engine *OutputEngine) sendStops(ctx context.Context, targets OutputTargets) error {
	engine.controller.commandMu.Lock()
	defer engine.controller.commandMu.Unlock()
	problems := []error{}
	if len(targets.Narrow) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := engine.controller.stopNarrowLocked("统一关闭输出"); err != nil {
			problems = append(problems, err)
		}
	}
	if len(targets.Legacy) > 0 {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(problems, err)...)
		}
		if err := engine.controller.sendLegacyEnableLocked(targets.Legacy, false, 0, "统一"); err != nil {
			problems = append(problems, err)
		}
	}
	for _, source := range targets.Special {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(problems, err)...)
		}
		if err := engine.controller.stopSpecialLocked(source, false); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

func (engine *OutputEngine) trackStopTargets(requested OutputTargets) OutputTargets {
	engine.controller.commandMu.Lock()
	defer engine.controller.commandMu.Unlock()
	engine.controller.mu.Lock()
	state := engine.controller.snapshotLocked()
	targets := mergeEngineTargets(requested, ControllerOutputTargets(state))
	targets = engineUnclosedTargets(state, targets)
	current := ControllerOutputTargets(state)
	missing := subtractEngineTargets(targets, current)
	if missing.Empty() {
		engine.controller.mu.Unlock()
		return targets
	}
	engine.restoreTargetsLocked(missing)
	snapshot := engine.controller.changedLocked()
	engine.controller.mu.Unlock()
	engine.controller.publish(snapshot)
	return targets
}

func (engine *OutputEngine) targetsClosed(state Snapshot, targets OutputTargets) (bool, error) {
	remaining := engineUnclosedTargets(state, targets)
	if remaining.Empty() {
		return true, nil
	}
	for _, address := range remaining.Legacy {
		card := state.Legacy[address-1]
		if card.EnableResult == "error" && !card.Closing {
			return false, fmt.Errorf(
				"%w：Signal%02d %s",
				ErrOutputUnconfirmed,
				address,
				card.Status,
			)
		}
	}
	for _, address := range remaining.Narrow {
		channel := state.Narrow[address-1]
		if !channel.Pending && channel.Tone == "error" {
			return false, fmt.Errorf(
				"%w：PA%d %s",
				ErrOutputUnconfirmed,
				address,
				channel.Status,
			)
		}
	}
	for _, source := range remaining.Special {
		failed := slices.Contains(state.Special.Unconfirmed, source)
		pending := slices.Contains(state.Special.PendingStops, source)
		if failed && !pending {
			return false, fmt.Errorf(
				"%w：Signal%02d %s",
				ErrOutputUnconfirmed,
				source,
				state.Special.Status,
			)
		}
	}
	return false, nil
}

// RestoreTargets preserves a recovery journal's possible outputs as unknown.
// It never sends a command or creates an output timer.
func (engine *OutputEngine) RestoreTargets(targets OutputTargets) {
	engine.controller.commandMu.Lock()
	defer engine.controller.commandMu.Unlock()
	engine.controller.mu.Lock()
	engine.restoreTargetsLocked(targets)
	snapshot := engine.controller.changedLocked()
	engine.controller.mu.Unlock()
	engine.controller.publish(snapshot)
}

func (engine *OutputEngine) restoreTargetsLocked(targets OutputTargets) {
	var restored outputTargets
	for _, address := range targets.Legacy {
		if address >= 1 && address <= len(restored.legacy) {
			restored.legacy[address-1] = true
			engine.controller.state.Legacy[address-1].EnableConfirmed = false
		}
	}
	for _, address := range targets.Narrow {
		if address >= 1 && address <= len(restored.narrow) {
			restored.narrow[address-1] = true
			engine.controller.state.Narrow[address-1].Confirmed = false
		}
	}
	for _, source := range targets.Special {
		if source == 5 || source == 6 {
			restored.special[source-5] = true
		}
	}
	engine.controller.markInterruptedOutputsLocked(restored)
}

func ControllerOutputTargets(state Snapshot) OutputTargets {
	targets := emptyOutputTargets()
	for _, card := range state.Legacy {
		inFlight := card.Closing || card.EnableResult == "pending"
		if card.Enabled || inFlight {
			targets.Legacy = append(targets.Legacy, card.Address)
		}
	}
	for _, channel := range state.Narrow {
		inFlight := channel.Pending || channel.Closing
		if channel.Enabled || inFlight {
			targets.Narrow = append(targets.Narrow, channel.Address)
		}
	}
	for _, output := range state.Special.ActiveOutputs {
		targets.Special = append(targets.Special, output.Source)
	}
	targets.Special = append(targets.Special, state.Special.PendingStarts...)
	targets.Special = append(targets.Special, state.Special.PendingStops...)
	targets.Special = append(targets.Special, state.Special.Unconfirmed...)
	slices.Sort(targets.Special)
	targets.Special = slices.Compact(targets.Special)
	return targets
}

func emptyOutputTargets() OutputTargets {
	return OutputTargets{Legacy: []int{}, Narrow: []int{}, Special: []int{}}
}

func validateEngineChannels(channels []int, low, high int) error {
	seen := map[int]bool{}
	for _, channel := range channels {
		outOfRange := channel < low || channel > high
		if outOfRange || seen[channel] {
			return fmt.Errorf("地址必须在 %d～%d 内且不能重复", low, high)
		}
		seen[channel] = true
	}
	return nil
}

func validateEngineTargets(targets OutputTargets) error {
	if err := validateEngineChannels(targets.Legacy, 1, 4); err != nil {
		return err
	}
	if err := validateEngineChannels(targets.Narrow, 1, 2); err != nil {
		return err
	}
	return validateEngineChannels(targets.Special, 5, 6)
}

func mergeEngineTargets(first, second OutputTargets) OutputTargets {
	merge := func(a, b []int) []int {
		combined := append(append([]int{}, a...), b...)
		slices.Sort(combined)
		return slices.Compact(combined)
	}
	return OutputTargets{
		Legacy:  merge(first.Legacy, second.Legacy),
		Narrow:  merge(first.Narrow, second.Narrow),
		Special: merge(first.Special, second.Special),
	}
}

func subtractEngineTargets(first, second OutputTargets) OutputTargets {
	subtract := func(a, b []int) []int {
		values := []int{}
		for _, value := range a {
			if !slices.Contains(b, value) {
				values = append(values, value)
			}
		}
		return values
	}
	return OutputTargets{
		Legacy:  subtract(first.Legacy, second.Legacy),
		Narrow:  subtract(first.Narrow, second.Narrow),
		Special: subtract(first.Special, second.Special),
	}
}

func engineUnclosedTargets(state Snapshot, targets OutputTargets) OutputTargets {
	remaining := emptyOutputTargets()
	for _, address := range targets.Legacy {
		if address < 1 || address > len(state.Legacy) {
			continue
		}
		card := state.Legacy[address-1]
		closed := card.EnableConfirmed && !card.Enabled && !card.Closing && card.EnableResult == "success"
		if !closed {
			remaining.Legacy = append(remaining.Legacy, address)
		}
	}
	for _, address := range targets.Narrow {
		if address < 1 || address > len(state.Narrow) {
			continue
		}
		channel := state.Narrow[address-1]
		closed := channel.Confirmed && !channel.Enabled && !channel.Pending && !channel.Closing
		if !closed {
			remaining.Narrow = append(remaining.Narrow, address)
		}
	}
	activeSpecial := ControllerOutputTargets(state).Special
	for _, source := range targets.Special {
		name := fmt.Sprintf("Signal%02d", source)
		closed := slices.Contains(state.RecentStops, name) && !slices.Contains(activeSpecial, source)
		if !closed {
			remaining.Special = append(remaining.Special, source)
		}
	}
	return remaining
}
