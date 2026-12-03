package victoriametrics

import "cscs.ch/hpcdata/util"

const dcgmMetricPrefix = "cray_storage.dcgm."
const dcgmMetricValueSuffix = "_value"

var dcgmMetrics = map[string]string{
	"sm_clock":                          "MHz",
	"memory_clock":                      "MHz",
	"memory_temp":                       "°C",
	"gpu_temp":                          "°C",
	"power_usage":                       "W",
	"total_energy_consumption":          "mJ",
	"power_management_limit":            "W",
	"power_management_limit_min":        "W",
	"power_management_limit_max":        "W",
	"power_management_limit_default":    "W",
	"enforced_power_limit":              "W",
	"pcie_tx_throughput":                "KB/s",
	"pcie_rx_throughput":                "KB/s",
	"pcie_replay_counter":               "count",
	"gpu_utilization":                   "%",
	"mem_copy_utilization":              "%",
	"enc_utilization":                   "%",
	"dec_utilization":                   "%",
	"xid_errors":                        "gauge",
	"power_violation":                   "ns",
	"thermal_violation":                 "ns",
	"sync_boost_violation":              "ns",
	"board_limit_violation":             "ns",
	"low_util_violation":                "ns",
	"reliability_violation":             "ns",
	"fb_free":                           "MiB",
	"fb_used":                           "MiB",
	"fb_resv":                           "MiB",
	"ecc_sbe_volatile_total":            "count",
	"ecc_dbe_volatile_total":            "count",
	"ecc_sbe_aggregate_total":           "count",
	"ecc_dbe_aggregate_total":           "count",
	"retired_pages_sbe":                 "count",
	"retired_pages_dbe":                 "count",
	"retired_pages_pending":             "count", // depends on documentation version. might be a boolean gauge
	"uncorrectable_remapped_rows":       "count",
	"correctable_remapped_rows":         "count",
	"row_remap_failure":                 "gauge",
	"nvlink_flit_crc_error_count_total": "count",
	"nvlink_data_crc_error_count_total": "count",
	"nvlink_replay_error_count_total":   "count",
	"nvlink_recovery_error_count_total": "count",
	"nvlink_bandwidth_total":            "MB/s",
	"vgpu_instance_license_status":      "gauge",
	"sm_active":                         "%",
	"sm_occupancy":                      "%",
	"tensor_active":                     "%",
	"dram_active":                       "%",
	"fp64_active":                       "%",
	"fp32_active":                       "%",
	"fp16_active":                       "%",
	"pcie_tx_bytes":                     "B/s",
	"pcie_rx_bytes":                     "B/s",
	"nvlink_tx_bytes":                   "B/s",
	"nvlink_rx_bytes":                   "B/s",
}

const vmstatMetricPrefix = "cray_storage.cray_vmstat."
const vmstatMetricValueSuffix = "_value"

var vmstatMetrics = map[string]string{
	"cpu_id":    "%",
	"cpu_sy":    "%",
	"cpu_us":    "%",
	"cpu_wa":    "%",
	"io_bi":     "blocks/s",
	"io_bo":     "blocks/s",
	"mem_buff":  "KiB",
	"mem_cache": "KiB",
	"mem_free":  "KiB",
	"mem_swpd":  "KiB",
	"procs_b":   "count",
	"procs_r":   "count",
	"swap_si":   "KiB/s",
	"swap_so":   "KiB/s",
	"system_cs": "/s",
	"system_in": "/s",
}

type vmstatTransform struct {
	VMName string  // full VictoriaMetrics metric name on turnen
	Rate   bool    // raw counter: query via rate(...[2m]) keep_metric_names
	Scale  float64 // multiply the returned value by this to get the classic unit
}

// turnen (openchami): vmstat-equivalent metrics live under node_exporter-style
// names with prefix node_ (component="vmstat" for /proc/vmstat, component="meminfo"
// for /proc/meminfo). Values are normalized to the classic units (see vmstatMetrics):
//   - meminfo gauges are bytes, multiplied by 1/1024 to get KiB
//   - /proc/vmstat counters (pages, kB) are converted to rates VM-side via rate(),
//     then scaled: pgpgin/pgpgout count in KiB (≈ blocks/s for 1 KiB blocks),
//     pswpin/pswpout count in 4 KiB pages
var turnenVmstatMapping = map[string]vmstatTransform{
	"io_bi":     {VMName: "node_pgpgin", Rate: true, Scale: 1},
	"io_bo":     {VMName: "node_pgpgout", Rate: true, Scale: 1},
	"swap_si":   {VMName: "node_pswpin", Rate: true, Scale: 4},
	"swap_so":   {VMName: "node_pswpout", Rate: true, Scale: 4},
	"mem_free":  {VMName: "node_mem_free", Rate: false, Scale: 1.0 / 1024.0},
	"mem_buff":  {VMName: "node_buffers", Rate: false, Scale: 1.0 / 1024.0},
	"mem_cache": {VMName: "node_cached", Rate: false, Scale: 1.0 / 1024.0},
}

// resolve a short vmstat metric name for a cluster's VictoriaMetrics scheme.
//   - vm == nil selects the classic clariden/daint naming (cray_storage.cray_vmstat.<name>_value);
//   - vm != nil (e.g. turnen) maps the short name to its node_* equivalent and rejects names unavailable on that cluster.
func VMStatInfo(metricName string, vm *util.VMConfig) (MetricInfo, bool) {
	unit, ok := vmstatMetrics[metricName]
	if !ok {
		return MetricInfo{}, false
	}
	if vm == nil {
		return MetricInfo{VMMetric: vmstatMetricPrefix + metricName + vmstatMetricValueSuffix, Unit: unit}, true
	}
	t, ok := turnenVmstatMapping[metricName]
	if !ok {
		return MetricInfo{}, false
	}
	return MetricInfo{VMMetric: t.VMName, Unit: unit}, true
}

// VMStatTransform returns the turnen-specific query/value transform for a short
// vmstat metric name. ok is false for classic clusters (no transform needed) or
// unknown/unavailable names.
func VMStatTransform(metricName string, vm *util.VMConfig) (vmstatTransform, bool) {
	if vm == nil {
		return vmstatTransform{}, false
	}
	t, ok := turnenVmstatMapping[metricName]
	return t, ok
}

type MetricInfo struct {
	VMMetric string // full Prometheus metric name as stored in VictoriaMetrics
	Unit     string // metric unit
}

// map short metric names to full VictoriaMetrics metric names and units
func buildSupportedMetrics(prefix string, suffix string, metrics map[string]string) map[string]MetricInfo {
	m := make(map[string]MetricInfo, len(metrics))
	for name, unit := range metrics {
		m[name] = MetricInfo{VMMetric: prefix + name + suffix, Unit: unit}
	}
	return m
}

var SupportedDCGMMetrics = buildSupportedMetrics(dcgmMetricPrefix, dcgmMetricValueSuffix, dcgmMetrics)
var SupportedVmstatMetrics = buildSupportedMetrics(vmstatMetricPrefix, vmstatMetricValueSuffix, vmstatMetrics)

// turnen (openchami): DCGM short names that are stored under a different
// metric name than prefix + short name
var turnenDCGMRenames = map[string]string{
	"pcie_tx_bytes":          "pcie_tx_bytes_per_second",
	"pcie_rx_bytes":          "pcie_rx_bytes_per_second",
	"nvlink_tx_bytes":        "nvlink_tx_bytes_per_second",
	"nvlink_rx_bytes":        "nvlink_rx_bytes_per_second",
	"nvlink_bandwidth_total": "nvlink_throughput_bytes_per_second",
}

// turnen (openchami): classic catalog entries that have no turnen equivalent
var turnenDCGMUnavailable = map[string]bool{
	"ecc_sbe_volatile_total":            true,
	"ecc_dbe_volatile_total":            true,
	"ecc_sbe_aggregate_total":           true,
	"ecc_dbe_aggregate_total":           true,
	"retired_pages_sbe":                 true,
	"retired_pages_dbe":                 true,
	"retired_pages_pending":             true,
	"uncorrectable_remapped_rows":       true,
	"correctable_remapped_rows":         true,
	"row_remap_failure":                 true,
	"nvlink_flit_crc_error_count_total": true,
	"nvlink_data_crc_error_count_total": true,
	"nvlink_replay_error_count_total":   true,
	"nvlink_recovery_error_count_total": true,
	"vgpu_instance_license_status":      true,
	"pcie_tx_throughput":                true,
	"pcie_rx_throughput":                true,
	"pcie_replay_counter":               true,
}

// resolve a short DCGM metric name for a cluster's VictoriaMetrics scheme.
// vm == nil selects the classic clariden/daint naming (cray_storage.dcgm.<name>_value)
func DCGMInfo(metricName string, vm *util.VMConfig) (MetricInfo, bool) {
	info, ok := SupportedDCGMMetrics[metricName]
	if !ok {
		return MetricInfo{}, false
	}
	if vm == nil {
		return info, true
	}
	if turnenDCGMUnavailable[metricName] {
		return MetricInfo{}, false
	}
	name, renamed := turnenDCGMRenames[metricName]
	if !renamed {
		name = metricName
	}
	unit := info.Unit
	if metricName == "nvlink_bandwidth_total" {
		unit = "B/s" // turnen's nvlink_throughput_bytes_per_second is bytes/s, not MB/s
	}
	return MetricInfo{VMMetric: vm.DCGMPrefix + name + vm.ValueSuffix, Unit: unit}, true
}

var SupportedVmstatGroups = map[string][]string{
	"cpu":    {"cpu_id", "cpu_sy", "cpu_us", "cpu_wa"},
	"io":     {"io_bi", "io_bo"},
	"mem":    {"mem_buff", "mem_cache", "mem_free", "mem_swpd"},
	"procs":  {"procs_b", "procs_r"},
	"swap":   {"swap_si", "swap_so"},
	"system": {"system_cs", "system_in"},
}

// vmstat groups used as proof-of-principle on turnen: io, swap, mem (without mem_swpd)
// other groups either are totally absent, or don't have an obvious equivalent
var SupportedTurnenVmstatGroups = map[string][]string{
	"io":   {"io_bi", "io_bo"},
	"mem":  {"mem_buff", "mem_cache", "mem_free"},
	"swap": {"swap_si", "swap_so"},
}

// supported groups for a cluster's VictoriaMetrics scheme
func VMStatGroups(vm *util.VMConfig) map[string][]string {
	if vm == nil {
		return SupportedVmstatGroups
	}
	return SupportedTurnenVmstatGroups
}
