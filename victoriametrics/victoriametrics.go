package victoriametrics

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"cscs.ch/hpcdata/elastic"
	"cscs.ch/hpcdata/logging"
	"cscs.ch/hpcdata/util"
)

const wanted_num_timestamps = 5000

type Client struct {
	baseURL string
	token   string
}

type queryResponse struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string        `json:"resultType"`
		Result     []querySeries `json:"result"`
	} `json:"data"`
}

type querySeries struct {
	Metric map[string]string `json:"metric"`
	Values [][]interface{}   `json:"values"`
}

func NewClient(config *util.Config) *Client {
	return &Client{
		baseURL: config.VictoriaMetrics.URL,
		token:   config.VictoriaMetrics.Token,
	}
}

func (c *Client) GetDcgmMetric(metricName string, nodes []util.Node, from time.Time, to time.Time, vcluster string, vm *util.VMConfig, logger *zerolog.Logger) (*elastic.DcgmMetric, error) {
	if logger == nil {
		logger = logging.Get()
	}

	info, ok := DCGMInfo(metricName, vm)
	if !ok {
		return nil, fmt.Errorf("Unsupported DCGM metric: %v", metricName)
	}

	queryVcluster := vcluster
	hostLabel := "hostname"
	gpuLabel := "gpu_id"
	gpuValuePrefix := ""
	if vm != nil {
		if vm.Vcluster != "" {
			queryVcluster = vm.Vcluster
		}
		if vm.HostLabel != "" {
			hostLabel = vm.HostLabel
		}
		if vm.GPULabel != "" {
			gpuLabel = vm.GPULabel
		}
		gpuValuePrefix = vm.GPUValuePrefix
	}

	step := getStep(from, to, 10*time.Second) // [TO DO] avoid hard-coding the step duration
	query := buildNodeRegexQuery(info.VMMetric, queryVcluster, hostLabel, nodes)

	logger.Debug().Msgf("VictoriaMetrics metric=%v query=%v start=%v end=%v step=%v", metricName, query, from.Unix(), to.Unix(), step)

	resp, err := c.queryRange(query, from, to, step, logger)
	if err != nil {
		return nil, fmt.Errorf("Failed querying VictoriaMetrics for metric %v: %w", metricName, err)
	}

	stepDuration, err := time.ParseDuration(step)
	if err != nil {
		return nil, fmt.Errorf("Failed parsing step duration %v: %w", step, err)
	}

	ret := elastic.DcgmMetric{MetricByNode: map[string][]elastic.DcgmDataIndexed{}}

	if len(resp.Data.Result) == 0 {
		return &ret, nil
	}

	// Build a time grid aligned to the requested step
	numPoints := int(to.Sub(from).Seconds()/stepDuration.Seconds()) + 1
	ret.Time = make([]time.Time, numPoints)
	for i := range numPoints {
		ret.Time[i] = from.Add(time.Duration(i) * stepDuration)
	}

	for _, series := range resp.Data.Result {
		hostname := series.Metric[hostLabel]
		gpuIDStr := strings.TrimPrefix(series.Metric[gpuLabel], gpuValuePrefix)
		gpuID, err := strconv.Atoi(gpuIDStr)
		if err != nil {
			return nil, fmt.Errorf("Failed parsing %v=%v as integer", gpuLabel, gpuIDStr)
		}

		// Ensure the per-GPU slot exists and is zero-filled for the whole grid
		for len(ret.MetricByNode[hostname]) <= gpuID {
			ret.MetricByNode[hostname] = append(ret.MetricByNode[hostname], elastic.DcgmDataIndexed{})
			ret.MetricByNode[hostname][len(ret.MetricByNode[hostname])-1].Data = make([]float64, numPoints)
		}
		ret.MetricByNode[hostname][gpuID].GpuIndex = gpuID

		for _, pair := range series.Values {
			if len(pair) != 2 {
				continue
			}
			tsFloat, ok := pair[0].(float64)
			if !ok {
				logger.Warn().Msgf("Failed parsing timestamp %v as float64 from type %T, skipping sample", pair[0], pair[0])
				continue
			}
			valStr, ok := pair[1].(string)
			if !ok {
				logger.Warn().Msgf("Failed parsing value %v as string from type %T, skipping sample", pair[1], pair[1])
				continue
			}
			val, err := strconv.ParseFloat(valStr, 64)
			if err != nil {
				logger.Warn().Msgf("Failed parsing value %v as float64, skipping sample", valStr)
				continue
			}
			ts := time.Unix(int64(tsFloat), 0)
			idx := int(ts.Sub(from).Seconds() / stepDuration.Seconds())
			if idx >= 0 && idx < numPoints {
				ret.MetricByNode[hostname][gpuID].Data[idx] = val
			} else {
				logger.Warn().Msgf("Time index %v falling out of bounds [%v, %v)", idx, 0, numPoints)
			}
		}
	}

	return &ret, nil
}

type vmstatMetric struct {
	Time         []time.Time
	MetricByNode map[string][]float64
}

func (c *Client) GetVmstatMetric(metricName string, nodes []util.Node, from time.Time, to time.Time, vcluster string, vm *util.VMConfig, logger *zerolog.Logger) (*vmstatMetric, error) {
	if logger == nil {
		logger = logging.Get()
	}

	info, ok := VMStatInfo(metricName, vm)
	if !ok {
		return nil, fmt.Errorf("Unsupported vmstat metric: %v", metricName)
	}

	queryVcluster, hostLabel := vmstatQueryParams(vcluster, vm)
	transform, _ := VMStatTransform(metricName, vm)
	query := buildVmstatSelector(info.VMMetric, transform, queryVcluster, hostLabel, nodes)
	seriesByNode, err := c.fetchVmstatSeries(map[string]string{metricName: info.VMMetric}, []string{query}, from, to, queryVcluster, hostLabel, vm, logger)
	if err != nil {
		return nil, err
	}

	ret := vmstatMetric{Time: seriesByNode.Time, MetricByNode: map[string][]float64{}}
	for nid, metrics := range seriesByNode.MetricByNode {
		ret.MetricByNode[nid] = metrics[metricName]
	}
	return &ret, nil
}

type vmstatGroupMetric struct {
	Time         []time.Time
	MetricByNode map[string]map[string][]float64
}

func (c *Client) GetVmstatGroup(group string, nodes []util.Node, from time.Time, to time.Time, vcluster string, vm *util.VMConfig, logger *zerolog.Logger) (*vmstatGroupMetric, error) {
	if logger == nil {
		logger = logging.Get()
	}

	metricNames, ok := VMStatGroups(vm)[group]
	if !ok {
		return nil, fmt.Errorf("Unsupported vmstat metric group: %v. Supported groups: %v", group, supportedVmstatGroupNames(vm))
	}

	queryVcluster, hostLabel := vmstatQueryParams(vcluster, vm)
	// map short name -> full VM metric name under the cluster's scheme (the same
	// names the queries select, so response series can be dispatched by __name__)
	vmMetricByName := make(map[string]string, len(metricNames))
	for _, name := range metricNames {
		info, ok := VMStatInfo(name, vm)
		if !ok {
			return nil, fmt.Errorf("Unsupported vmstat metric: %v", name)
		}
		vmMetricByName[name] = info.VMMetric
	}
	// build one query per rate-class (turnen mixes raw counters and gauges in a group)
	queries, err := buildVmstatGroupQueries(metricNames, queryVcluster, hostLabel, nodes, vm)
	if err != nil {
		return nil, err
	}

	return c.fetchVmstatSeries(vmMetricByName, queries, from, to, queryVcluster, hostLabel, vm, logger)
}

func vmstatQueryParams(vcluster string, vm *util.VMConfig) (string, string) {
	queryVcluster := vcluster
	hostLabel := "hostname"
	if vm != nil {
		if vm.Vcluster != "" {
			queryVcluster = vm.Vcluster
		}
		if vm.HostLabel != "" {
			hostLabel = vm.HostLabel
		}
	}
	return queryVcluster, hostLabel
}

// selector for a single vmstat metric, applying the turnen counter->rate
// transform when needed
func buildVmstatSelector(vmMetric string, transform vmstatTransform, vcluster string, hostLabel string, nodes []util.Node) string {
	selector := buildNodeRegexQuery(vmMetric, vcluster, hostLabel, nodes)
	if transform.Rate {
		return fmt.Sprintf("rate(%s[2m]) keep_metric_names", selector)
	}
	return selector
}

// build the (up to two) series selectors covering all metrics of a vmstat group:
// gauges as a plain selector, raw counters (turnen only) wrapped in rate()
func buildVmstatGroupQueries(metricNames []string, vcluster string, hostLabel string, nodes []util.Node, vm *util.VMConfig) ([]string, error) {
	gauges := make([]string, 0, len(metricNames))
	counters := make([]string, 0, len(metricNames))
	for _, name := range metricNames {
		info := SupportedVmstatMetrics[name]
		transform, isTurnen := VMStatTransform(name, vm)
		if isTurnen {
			if transform.Rate {
				counters = append(counters, regexp.QuoteMeta(transform.VMName))
			} else {
				gauges = append(gauges, regexp.QuoteMeta(transform.VMName))
			}
			continue
		}
		gauges = append(gauges, regexp.QuoteMeta(info.VMMetric))
	}

	queries := make([]string, 0, 2)
	if len(gauges) > 0 {
		queries = append(queries, buildVmstatNameRegexQuery(gauges, vcluster, hostLabel, nodes, false))
	}
	if len(counters) > 0 {
		queries = append(queries, buildVmstatNameRegexQuery(counters, vcluster, hostLabel, nodes, true))
	}
	if len(queries) == 0 {
		return nil, fmt.Errorf("no queryable metrics in vmstat group")
	}
	return queries, nil
}

// build a PromQL series selector matching several vmstat metric names at once
func buildVmstatNameRegexQuery(names []string, vcluster string, hostLabel string, nodes []util.Node, rate bool) string {
	nameRegex := "(" + strings.Join(names, "|") + ")"
	selector := fmt.Sprintf(`{__name__=~%s, vcluster=%s, %s=~"%s"}`,
		strconv.Quote(nameRegex),
		strconv.Quote(vcluster),
		hostLabel,
		buildNodeHostnameRegex(nodes),
	)
	if rate {
		return fmt.Sprintf("rate(%s[2m]) keep_metric_names", selector)
	}
	return selector
}

// run one or several query_range calls for one or several vmstat metrics sharing
// the same vcluster/host filters (a single metric may need one query, a group
// with mixed gauge/counter classes needs up to two), and assemble the returned
// series on a shared time grid
func (c *Client) fetchVmstatSeries(vmMetricByName map[string]string, queries []string, from time.Time, to time.Time, vcluster string, hostLabel string, vm *util.VMConfig, logger *zerolog.Logger) (*vmstatGroupMetric, error) {
	vmNameByMetric := make(map[string]string, len(vmMetricByName))
	for shortName, vmMetric := range vmMetricByName {
		vmNameByMetric[vmMetric] = shortName
	}

	step := getStep(from, to, 10*time.Second) // [TO DO] avoid hard-coding the step duration
	logger.Debug().Msgf("VictoriaMetrics vmstat metrics=%v queries=%v start=%v end=%v step=%v", vmMetricByName, queries, from.Unix(), to.Unix(), step)

	stepDuration, err := time.ParseDuration(step)
	if err != nil {
		return nil, fmt.Errorf("Failed parsing step duration %v: %w", step, err)
	}

	numPoints := int(to.Sub(from).Seconds()/stepDuration.Seconds()) + 1
	ret := vmstatGroupMetric{Time: make([]time.Time, numPoints), MetricByNode: map[string]map[string][]float64{}}
	for i := range numPoints {
		ret.Time[i] = from.Add(time.Duration(i) * stepDuration)
	}

	for _, query := range queries {
		resp, err := c.queryRange(query, from, to, step, logger)
		if err != nil {
			return nil, fmt.Errorf("Failed querying VictoriaMetrics for vmstat metrics %v: %w", vmMetricByName, err)
		}

		for _, series := range resp.Data.Result {
			hostname := series.Metric[hostLabel]
			shortName, ok := vmNameByMetric[series.Metric["__name__"]]
			if !ok {
				logger.Warn().Msgf("Unexpected metric name %q in vmstat response, skipping series", series.Metric["__name__"])
				continue
			}

			nodeMetrics, ok := ret.MetricByNode[hostname]
			if !ok {
				nodeMetrics = map[string][]float64{}
				for name := range vmMetricByName {
					nodeMetrics[name] = make([]float64, numPoints)
				}
				ret.MetricByNode[hostname] = nodeMetrics
			}

			scale := 1.0
			if transform, ok := VMStatTransform(shortName, vm); ok {
				scale = transform.Scale
			}

			for _, pair := range series.Values {
				if len(pair) != 2 {
					continue
				}
				tsFloat, ok := pair[0].(float64)
				if !ok {
					logger.Warn().Msgf("Failed parsing timestamp %v as float64 from type %T, skipping sample", pair[0], pair[0])
					continue
				}
				valStr, ok := pair[1].(string)
				if !ok {
					logger.Warn().Msgf("Failed parsing value %v as string from type %T, skipping sample", pair[1], pair[1])
					continue
				}
				val, err := strconv.ParseFloat(valStr, 64)
				if err != nil {
					logger.Warn().Msgf("Failed parsing value %v as float64, skipping sample", valStr)
					continue
				}
				ts := time.Unix(int64(tsFloat), 0)
				idx := int(ts.Sub(from).Seconds() / stepDuration.Seconds())
				if idx >= 0 && idx < numPoints {
					nodeMetrics[shortName][idx] = val * scale
				} else {
					logger.Warn().Msgf("Time index %v falling out of bounds [%v, %v)", idx, 0, numPoints)
				}
			}
		}
	}

	return &ret, nil
}

func (c *Client) queryRange(query string, from time.Time, to time.Time, step string, logger *zerolog.Logger) (*queryResponse, error) {
	if logger == nil {
		logger = logging.Get()
	}

	params := url.Values{}
	params.Set("query", query)
	params.Set("start", strconv.FormatInt(from.Unix(), 10))
	params.Set("end", strconv.FormatInt(to.Unix(), 10))
	params.Set("step", step)

	requestURL := fmt.Sprintf("%v/select/0/prometheus/api/v1/query_range?%v", c.baseURL, params.Encode())
	logger.Debug().Msgf("VictoriaMetrics query_range URL=%v", requestURL)

	headers := map[string]string{
		"Authorization": fmt.Sprintf("Bearer %v", c.token),
	}

	resp, err := util.DoRequest("GET", requestURL, headers, nil)
	if err != nil {
		return nil, err
	}
	if err := util.CheckResponse(resp); err != nil {
		return nil, err
	}

	// log the entire response [!! only for debugging !!]
	//logger.Debug().Msgf("VictoriaMetrics query_range response: %v", string(resp.ResponseData))

	var parsed queryResponse
	if err := json.Unmarshal(resp.ResponseData, &parsed); err != nil {
		return nil, fmt.Errorf("Failed unmarshaling VictoriaMetrics response: %w", err)
	}

	if parsed.Status != "success" {
		return nil, fmt.Errorf("VictoriaMetrics query_range returned non-success status %q for query %q", parsed.Status, query)
	}

	if parsed.Data.ResultType != "matrix" {
		return nil, fmt.Errorf("Unexpected result type different from matrix: %q", parsed.Data.ResultType)
	}

	return &parsed, nil
}

// build a PromQL regex matching a list of hostnames
func buildNodeHostnameRegex(nodes []util.Node) string {
	hostnames := make([]string, 0, len(nodes))
	for _, n := range nodes {
		hostnames = append(hostnames, regexp.QuoteMeta(n.Nid))
	}
	return strings.Join(hostnames, "|")
}

// build a PromQL query that filters by vcluster and by a regex list of hostnames
func buildNodeRegexQuery(metric string, vcluster string, hostLabel string, nodes []util.Node) string {
	return fmt.Sprintf(`%v{vcluster="%v", %v=~"%v"}`, metric, vcluster, hostLabel, buildNodeHostnameRegex(nodes))
}

func supportedVmstatGroupNames(vm *util.VMConfig) []string {
	groups := VMStatGroups(vm)
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// This is a rewrite of elastic.go get_interval
// [TO DO]: avoid duplication
func getStep(from, to time.Time, minStep time.Duration) string {
	totalSec := to.Sub(from).Seconds()
	autoStepSec := math.Ceil(totalSec / wanted_num_timestamps)
	if autoStepSec < minStep.Seconds() {
		return fmt.Sprintf("%vs", math.Ceil(minStep.Seconds()))
	}
	return fmt.Sprintf("%vs", autoStepSec)
}
