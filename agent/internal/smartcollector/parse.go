package smartcollector

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/naluoxi/opscairn/proto/diskhealth"
)

type object = map[string]any

func obj(value any) object {
	v, _ := value.(map[string]any)
	return v
}
func text(value any) string {
	v, _ := value.(string)
	return v
}
func exact(m object, key string) *string {
	value := m[key]
	if s, ok := m[key+"_s"].(string); ok {
		value = s
	}
	var s string
	switch v := value.(type) {
	case json.Number:
		s = v.String()
	case string:
		s = v
	default:
		return nil
	}
	if len(s) > 128 {
		return nil
	}
	number, ok := new(big.Int).SetString(s, 10)
	if !ok || number.Sign() < 0 {
		return nil
	}
	s = number.String()
	return &s
}
func number(m object, key string) *string {
	if n := exact(m, key); n != nil {
		return n
	}
	if n, ok := m[key].(json.Number); ok {
		s := n.String()
		return &s
	}
	return nil
}
func decode(data []byte) (object, error) {
	var root object
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	err := decoder.Decode(&root)
	return root, err
}
func metric(value *string, unit, source string) diskhealth.Value {
	status := "unsupported"
	if value != nil {
		status = "ok"
	}
	return diskhealth.Value{Value: value, Unit: unit, Source: source, Status: status}
}
func Parse(data []byte, path, access, protocol string, exit int) (diskhealth.Disk, error) {
	root, err := decode(data)
	if err != nil || root == nil {
		return diskhealth.Disk{}, fmt.Errorf("invalid_json")
	}
	disk := diskhealth.Disk{Path: path, AccessType: access, Protocol: protocol, Status: "ok", Health: "unknown", ExitStatus: exit, Metrics: map[string]diskhealth.Value{}, SelfTest: diskhealth.SelfTest{Status: "unsupported"}}
	for _, key := range diskhealth.MetricKeys {
		disk.Metrics[key] = metric(nil, "", "")
	}
	disk.Model = text(root["model_name"])
	if disk.Model == "" {
		disk.Model = text(root["product"])
	}
	disk.Serial = text(root["serial_number"])
	if p := text(obj(root["device"])["protocol"]); p != "" {
		disk.Protocol = p
	}
	disk.Capacity = metric(exact(obj(root["user_capacity"]), "bytes"), "bytes", "user_capacity.bytes")
	identity := disk.Protocol + ":" + disk.Model + ":" + disk.Serial
	disk.IdentityQuality = "serial"
	if wwn := obj(root["wwn"]); len(wwn) > 0 && !strings.EqualFold(disk.Protocol, "NVMe") {
		b, _ := json.Marshal(wwn)
		identity = disk.Protocol + ":" + string(b)
		disk.IdentityQuality = "wwn"
	} else if disk.Serial == "" {
		identity = disk.Protocol + ":" + path + ":" + disk.Model
		disk.IdentityQuality = "path"
	}
	sum := sha256.Sum256([]byte(identity))
	disk.ID = hex.EncodeToString(sum[:])
	set := func(key string, value *string, unit, source string) { disk.Metrics[key] = metric(value, unit, source) }
	if passed, ok := obj(root["smart_status"])["passed"].(bool); ok {
		if passed {
			disk.Health = "healthy"
		} else {
			disk.Health = "critical"
		}
	}
	set("temperature", number(obj(root["temperature"]), "current"), "°C", "temperature.current")
	set("power_on_hours", exact(obj(root["power_on_time"]), "hours"), "hours", "power_on_time.hours")
	set("power_cycles", exact(root, "power_cycle_count"), "count", "power_cycle_count")
	nvme := obj(root["nvme_smart_health_information_log"])
	if len(nvme) > 0 {
		for _, pair := range []struct{ key, field, unit string }{{"power_on_hours", "power_on_hours", "hours"}, {"power_cycles", "power_cycles", "count"}, {"media_errors", "media_errors", "count"}, {"error_log_entries", "num_err_log_entries", "count"}, {"available_spare", "available_spare", "%"}, {"available_spare_threshold", "available_spare_threshold", "%"}, {"unsafe_shutdowns", "unsafe_shutdowns", "count"}, {"warning_temp_minutes", "warning_temp_time", "minutes"}, {"critical_temp_minutes", "critical_comp_time", "minutes"}, {"critical_warning", "critical_warning", "bitmask"}} {
			set(pair.key, exact(nvme, pair.field), pair.unit, "nvme."+pair.field)
		}
		if disk.Metrics["temperature"].Value == nil {
			set("temperature", number(nvme, "temperature"), "°C", "nvme.temperature")
		}
		for _, pair := range []struct{ key, field string }{{"bytes_written", "data_units_written"}, {"bytes_read", "data_units_read"}} {
			if v := exact(nvme, pair.field); v != nil {
				n, _ := new(big.Int).SetString(*v, 10)
				n.Mul(n, big.NewInt(512000))
				s := n.String()
				set(pair.key, &s, "bytes", "nvme."+pair.field)
			}
		}
		if v := exact(nvme, "percentage_used"); v != nil {
			n, _ := new(big.Int).SetString(*v, 10)
			remaining := int64(0)
			if n.Cmp(big.NewInt(100)) < 0 {
				remaining = 100 - n.Int64()
			}
			s := fmt.Sprint(remaining)
			set("remaining_life", &s, "%", "nvme.percentage_used")
		}
		if warning := exact(nvme, "critical_warning"); warning != nil && *warning != "0" && disk.Health != "critical" {
			disk.Health = "warning"
		}
		if sensors, ok := nvme["temperature_sensors"].([]any); ok {
			for _, v := range sensors {
				disk.Sensors = append(disk.Sensors, metric(number(object{"v": v}, "v"), "°C", "nvme.temperature_sensors"))
			}
		}
	} else {
		attributes, _ := obj(root["ata_smart_attributes"])["table"].([]any)
		for _, value := range attributes {
			attribute := obj(value)
			id := exact(attribute, "id")
			if id == nil {
				continue
			}
			name := text(attribute["name"])
			for _, item := range []struct{ id, key, match string }{{"5", "reallocated_sectors", "Reallocated_Sector"}, {"197", "pending_sectors", "Pending_Sector"}, {"198", "uncorrectable_sectors", "Uncorrectable"}, {"199", "udma_crc_errors", "CRC"}} {
				if *id == item.id && strings.Contains(name, item.match) {
					set(item.key, exact(obj(attribute["raw"]), "value"), "count", "ata."+*id)
				}
			}
		}
		if log := obj(obj(root["ata_smart_error_log"])["summary"]); log != nil {
			set("error_log_entries", exact(log, "count"), "count", "ata_smart_error_log.summary.count")
		}
		set("bytes_written", exact(obj(root["host_writes"]), "bytes"), "bytes", "host_writes.bytes")
		set("bytes_read", exact(obj(root["host_reads"]), "bytes"), "bytes", "host_reads.bytes")
	}
	logs := obj(root["nvme_self_test_log"])
	if len(logs) == 0 {
		logs = obj(obj(root["ata_smart_self_test_log"])["standard"])
		if len(logs) == 0 {
			logs = obj(obj(root["ata_smart_self_test_log"])["extended"])
		}
	}
	if len(logs) > 0 {
		disk.SelfTest.Status = "not_run"
	}
	if table, ok := logs["table"].([]any); ok && len(table) > 0 {
		latest := obj(table[0])
		result := obj(latest["self_test_result"])
		if len(result) == 0 {
			result = obj(latest["status"])
		}
		if description := text(result["string"]); description != "" {
			disk.SelfTest = diskhealth.SelfTest{Status: "ok", Result: description, Hours: exact(latest, "power_on_hours")}
			if passed, ok := result["passed"].(bool); ok {
				disk.SelfTest.Outcome = "failed"
				if passed {
					disk.SelfTest.Outcome = "passed"
				}
			} else if code := exact(result, "value"); code != nil && obj(latest["self_test_result"]) != nil {
				switch *code {
				case "0":
					disk.SelfTest.Outcome = "passed"
				case "5", "6", "7":
					disk.SelfTest.Outcome = "failed"
				}
			}
			if disk.SelfTest.Hours == nil {
				disk.SelfTest.Hours = exact(latest, "lifetime_hours")
			}
		}
	}
	if power := obj(root["power_mode"]); strings.Contains(strings.ToUpper(text(power["name"])), "STANDBY") || strings.Contains(strings.ToUpper(text(power["name"])), "SLEEP") {
		disk.Status = "sleeping"
		disk.Health = "unknown"
		disk.Code = "standby"
	} else if exit&7 != 0 {
		disk.Status = "partial"
		disk.Code = "command_failed"
		if disk.Health == "healthy" {
			disk.Health = "unknown"
		}
	}
	if exit >= 0 && exit&8 != 0 {
		disk.Health = "critical"
	}
	if exit >= 0 && exit&16 != 0 && disk.Health != "critical" {
		disk.Health = "warning"
	}
	if supported, ok := obj(root["smart_support"])["available"].(bool); ok && !supported {
		disk.Status = "unsupported"
		disk.Health = "unknown"
	}
	if disk.Status == "ok" && disk.Health == "unknown" {
		disk.Status = "unknown"
	}
	if disk.Status == "partial" || disk.Status == "sleeping" || disk.Status == "unknown" {
		for key, value := range disk.Metrics {
			if value.Value == nil {
				value.Status = "unknown"
				disk.Metrics[key] = value
			}
		}
	}
	return disk, nil
}
