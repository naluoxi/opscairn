package smartcollector

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// Optional local configuration uses duration strings and rejects unknown keys.
func LoadConfig(path string) (Config, error) {
	config := DefaultConfig()
	data, err := os.ReadFile(path)
	if err != nil {
		return config, err
	}
	if len(data) > 4096 {
		return config, fmt.Errorf("configuration too large")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return config, err
	}
	durations := map[string]*time.Duration{
		"hdd_temperature": &config.HDDTemperature, "hdd_full": &config.HDDFull,
		"ssd_temperature": &config.SSDTemperature, "ssd_idle": &config.SSDIdle,
		"nvme_temperature": &config.NVMeTemperature, "nvme_idle": &config.NVMeIdle,
		"nvme_fast": &config.NVMeFast, "ssd_full": &config.SSDFull, "idle_after": &config.IdleAfter,
	}
	for name, value := range fields {
		if target, ok := durations[name]; ok {
			var text string
			if json.Unmarshal(value, &text) != nil {
				return config, fmt.Errorf("%s requires a duration string", name)
			}
			duration, err := time.ParseDuration(text)
			if err != nil || duration < 5*time.Second || duration > 7*24*time.Hour {
				return config, fmt.Errorf("invalid duration: %s", name)
			}
			*target = duration
			continue
		}
		switch name {
		case "hot_celsius":
			err = json.Unmarshal(value, &config.HotCelsius)
		case "cool_celsius":
			err = json.Unmarshal(value, &config.CoolCelsius)
		case "busy_percent":
			err = json.Unmarshal(value, &config.BusyPercent)
		default:
			return config, fmt.Errorf("unknown setting: %s", name)
		}
		if err != nil {
			return config, fmt.Errorf("invalid setting: %s", name)
		}
	}
	if config.CoolCelsius >= config.HotCelsius || config.CoolCelsius < 0 || config.HotCelsius > 100 || config.BusyPercent <= 0 || config.BusyPercent > 100 {
		return config, fmt.Errorf("invalid temperature hysteresis or busy threshold")
	}
	return config, nil
}
