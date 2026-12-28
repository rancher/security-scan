package summarizer

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"

	kb "github.com/aquasecurity/kube-bench/check"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

const (
	DefaultOutputFileName       = "report.json"
	DefaultControlsDirectory    = "/etc/kube-bench/cfg"
	VersionMappingKey           = "version_mapping"
	TargetMappingKey            = "target_mapping"
	ConfigFilename              = "config.yaml"
	MasterControlsFilename      = "master.yaml"
	EtcdControlsFilename        = "etcd.yaml"
	NodeControlsFilename        = "node.yaml"
	MasterResultsFilename       = "master.json"
	EtcdResultsFilename         = "etcd.json"
	NodeResultsFilename         = "node.json"
	ControlPlaneResultsFilename = "controlplane.json"
	PoliciesResultsFilename     = "policies.json"
	TargetFactsFilename         = "target-facts.json"
	CurrentBenchmarkKey         = "current"
	DefaultErrorLogFileName     = "error.log"
)

type Summarizer struct {
	// mapping for k8s version to default benchmark version
	kubeToBenchmarkMap   map[string]string
	BenchmarkVersion     string
	ControlsDirectory    string
	InputDirectory       string
	OutputDirectory      string
	OutputFilename       string
	FailuresOnly         bool
	fullReport           *SummarizedReport
	groupWrappersMap     map[string]*GroupWrapper
	checkWrappersMaps    map[string]*CheckWrapper
	userSkip             map[string]bool
	defaultSkip          map[string]string
	notApplicable        map[string]string
	nodeSeen             map[NodeType]map[string]bool
	targetFactsMap       map[string]targetFacts
	BenchmarkToConfigMap map[string][]string
}

type State string

const (
	Pass          State = "P"
	Fail          State = "F"
	Skip          State = "S"
	Mixed         State = "M"
	NotApplicable State = "N"
	Warn          State = "W"

	SKIP kb.State = "SKIP"
	NA   kb.State = "NA"

	CheckTypeSkip = "skip"
)

type NodeType string

const (
	NodeTypeNone   NodeType = ""
	NodeTypeEtcd   NodeType = "e"
	NodeTypeMaster NodeType = "m"
	NodeTypeNode   NodeType = "n"
)

const (
	FilePathNodeTypeNone   string = ""
	FilePathNodeTypeEtcd   string = "etcd"
	FilePathNodeTypeMaster string = "master"
	FilePathNodeTypeNode   string = "node"
)

type CheckWrapper struct {
	ID                 string                       `yaml:"id" json:"id"`
	Text               string                       `json:"d"`
	Type               string                       `json:"tt"`
	Remediation        string                       `json:"r"`
	State              State                        `json:"s"`
	Scored             bool                         `json:"sc"`
	Result             map[kb.State]map[string]bool `json:"-"`
	NodeType           []NodeType                   `json:"t"`
	NodesMap           map[string]bool              `json:"-"`
	Nodes              []string                     `json:"n,omitempty"`
	Audit              string                       `json:"a"`
	AuditConfig        string                       `json:"ac"`
	TestInfo           []string                     `json:"ti"`
	Commands           []*exec.Cmd                  `json:"c"`
	ConfigCommands     []*exec.Cmd                  `json:"cc"`
	ActualValueNodeMap map[string]string            `json:"avmap"`
	ExpectedResult     string                       `json:"er"`
}

type GroupWrapper struct {
	ID            string          `yaml:"id" json:"id"`
	Text          string          `json:"d"`
	CheckWrappers []*CheckWrapper `json:"o"`
}

type SummarizedReport struct {
	Version       string                `json:"v"`
	Total         int                   `json:"t"`
	Fail          int                   `json:"f"`
	Pass          int                   `json:"p"`
	Warn          int                   `json:"w"`
	Skip          int                   `json:"s"`
	NotApplicable int                   `json:"na"`
	Nodes         map[NodeType][]string `json:"n"`
	GroupWrappers []*GroupWrapper       `json:"o"`
	// ActualValueMapData is the base64-encoded gzipped-compressed avmap data of all checks.
	ActualValueMapData string `json:"actual_value_map_data"`
}

type ActualValueGroup struct {
	ID                string              `yaml:"id" json:"id"`
	Text              string              `json:"description"`
	ActualValueChecks []*ActualValueCheck `json:"actual_value_checks"`
}

type ActualValueCheck struct {
	ID                 string            `yaml:"id" json:"id"`
	Text               string            `json:"description"`
	ActualValueNodeMap map[string]string `json:"actual_value_node_map"`
}

type skipConfig struct {
	Skip map[string][]string `json:"skip"`
}

type targetFacts struct {
	EmbeddedEtcd *bool `json:"embedded_etcd"`
}

func NewSummarizer(
	k8sVersion,
	benchmarkVersion,
	controlsDir,
	inputDir,
	outputDir,
	outputFilename,
	userSkipConfigFile,
	defaultSkipConfigFile,
	notApplicableConfigFile string,
	failuresOnly bool,
) (*Summarizer, error) {
	var err error
	s := &Summarizer{
		ControlsDirectory: controlsDir,
		InputDirectory:    inputDir,
		OutputDirectory:   outputDir,
		OutputFilename:    outputFilename,
		FailuresOnly:      failuresOnly,
		fullReport: &SummarizedReport{
			Nodes:         map[NodeType][]string{},
			GroupWrappers: []*GroupWrapper{},
		},
		groupWrappersMap:  map[string]*GroupWrapper{},
		checkWrappersMaps: map[string]*CheckWrapper{},
		nodeSeen:          map[NodeType]map[string]bool{},
		targetFactsMap:    map[string]targetFacts{},
	}
	if err := s.loadVersionMapping(); err != nil {
		return nil, fmt.Errorf("error loading version mapping: %w", err)
	}

	if err := s.loadTargetMapping(); err != nil {
		return nil, fmt.Errorf("error loading target mapping: %w", err)
	}

	if benchmarkVersion != "" {
		s.BenchmarkVersion = benchmarkVersion
	} else {
		s.BenchmarkVersion, err = s.getBenchmarkFor(k8sVersion)
		if err != nil {
			return nil, fmt.Errorf("error getting benchmarkVersion for k8s version %v: %v", k8sVersion, err)
		}
	}

	userSkip, err := GetUserSkipInfo(s.BenchmarkVersion, userSkipConfigFile)
	if err != nil {
		return nil, fmt.Errorf("error getting user skip info: %w", err)
	}
	s.userSkip = userSkip

	defaultSkip, err := GetChecksMapFromConfigFile(defaultSkipConfigFile)
	if err != nil {
		return nil, fmt.Errorf("error getting default skip info: %w", err)
	}
	s.defaultSkip = defaultSkip

	notApplicable, err := GetChecksMapFromConfigFile(notApplicableConfigFile)
	if err != nil {
		return nil, fmt.Errorf("error getting default skip info: %w", err)
	}
	s.notApplicable = notApplicable

	if err := s.loadControls(); err != nil {
		return nil, fmt.Errorf("error loading controls: %w", err)
	}
	return s, nil
}

func GetUserSkipInfo(benchmark, skipConfigFile string) (map[string]bool, error) {
	skipMap := map[string]bool{}
	sc := &skipConfig{}
	if skipConfigFile == "" {
		return skipMap, nil
	}
	skipConfigFile = filepath.Clean(skipConfigFile)
	data, err := os.ReadFile(skipConfigFile)
	if err != nil {
		return skipMap, fmt.Errorf("error reading file %v: %v", skipConfigFile, err)
	}
	err = json.Unmarshal(data, sc)
	if err != nil {
		return skipMap, fmt.Errorf("error unmarshalling skip str: %w", err)
	}
	skipArr, ok := sc.Skip[benchmark]
	if !ok {
		skipArr = sc.Skip[CurrentBenchmarkKey]
	}
	if len(skipArr) == 0 {
		return skipMap, nil
	}
	for _, v := range skipArr {
		skipMap[v] = true
	}
	slog.Debug("skipMap", "data", skipMap)
	return skipMap, nil
}

func GetChecksMapFromConfigFile(configFile string) (map[string]string, error) {
	checksMap := map[string]string{}
	if configFile == "" {
		return checksMap, nil
	}
	configFile = filepath.Clean(configFile)
	slog.Info("loading checks from config file", "path", configFile)
	data, err := os.ReadFile(configFile)
	if err != nil {
		return checksMap, fmt.Errorf("error reading file %v: %v", configFile, err)
	}
	if len(data) == 0 {
		return checksMap, nil
	}
	if err := json.Unmarshal(data, &checksMap); err != nil {
		return nil, fmt.Errorf("error unmarshalling config file %v: %v", configFile, err)
	}
	return checksMap, nil
}

func (s *Summarizer) getBenchmarkFor(k8sVersion string) (string, error) {
	if k8sVersion == "" {
		return "", nil
	}
	b, ok := s.kubeToBenchmarkMap[k8sVersion]
	if !ok {
		return "", fmt.Errorf("k8s version: %v not supported", k8sVersion)
	}
	return b, nil
}

func (s *Summarizer) processOneResultFileForHost(results *kb.Controls, hostname string) {
	for _, group := range results.Groups {
		for _, check := range group.Checks {
			slog.Info("process result file for host", "host", hostname, "id", check.ID, "state", check.State)
			slog.Debug("KB check", "data", check)
			cw := s.checkWrappersMaps[check.ID]
			if cw == nil {
				slog.Error("check found in results but not in spec", "checkID", check.ID)
				continue
			}
			if check.Type == CheckTypeSkip {
				check.State = NA
			}
			if msg, ok := s.notApplicable[check.ID]; ok {
				check.State = NA
				check.Remediation = msg
			} else if msg, ok := s.defaultSkip[check.ID]; ok {
				check.State = SKIP
				check.Remediation = msg
			} else if s.userSkip[check.ID] {
				check.State = SKIP
			}
			if cw.Result[check.State] == nil {
				cw.Result[check.State] = make(map[string]bool)
			}
			cw.Result[check.State][hostname] = true

			if cw.ActualValueNodeMap == nil {
				cw.ActualValueNodeMap = make(map[string]string)
			}
			cw.ActualValueNodeMap[hostname] = check.ActualValue

			resultCheckWrapper := getCheckWrapper(check)
			resultCheckWrapper.Result = cw.Result
			resultCheckWrapper.ActualValueNodeMap = cw.ActualValueNodeMap
			s.checkWrappersMaps[check.ID] = resultCheckWrapper
		}
	}
}

func (s *Summarizer) addNode(nodeType NodeType, hostname string) {
	if nodeType == NodeTypeNone {
		return
	}
	if !s.nodeSeen[nodeType][hostname] {
		s.nodeSeen[nodeType][hostname] = true
		s.fullReport.Nodes[nodeType] = append(s.fullReport.Nodes[nodeType], hostname)
	}
}

func (s *Summarizer) loadTargetFacts(hostname, path string) error {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return fmt.Errorf("error reading file %s: %w", path, err)
	}

	var facts targetFacts
	if err := json.Unmarshal(data, &facts); err != nil {
		return fmt.Errorf("error unmarshalling target facts %s: %w", path, err)
	}

	s.targetFactsMap[hostname] = facts
	return nil
}

func (s *Summarizer) summarizeForHost(hostname string) error {
	slog.Debug("summarizeForHost", "hostname", hostname)

	hostDir := fmt.Sprintf("%s/%s", s.InputDirectory, hostname)

	resultFilesPaths, err := filepath.Glob(fmt.Sprintf("%s/*.json", hostDir))
	if err != nil {
		return fmt.Errorf("error globing files: %w", err)
	}

	nodeTypeMapping := getResultsFileNodeTypeMapping()

	for _, resultFilePath := range resultFilesPaths {
		resultFile := filepath.Base(resultFilePath)
		if resultFile == TargetFactsFilename {
			if err := s.loadTargetFacts(hostname, resultFilePath); err != nil {
				return fmt.Errorf("error loading target facts: %w", err)
			}
			continue
		}

		nodeType, ok := nodeTypeMapping[resultFile]
		if !ok {
			slog.Error("unknown result file found", "filePath", resultFilePath)
			continue
		}
		s.addNode(nodeType, hostname)
		slog.Debug("host summary", "host", hostname, "resultFile", resultFile)
		// Load one result file
		// Marshal it into the results
		contents, err := os.ReadFile(filepath.Clean(resultFilePath))
		if err != nil {
			return fmt.Errorf("error reading file %+s: %v", resultFilePath, err)
		}

		results := &kb.OverallControls{}
		if err := json.Unmarshal(contents, results); err != nil {
			return fmt.Errorf("error unmarshalling: %w", err)
		}
		slog.Debug("unmarshaled results", "data", results.Controls[0])

		s.processOneResultFileForHost(results.Controls[0], hostname)
	}
	return nil
}

func (s *Summarizer) save() error {
	if _, err := os.Stat(s.OutputDirectory); os.IsNotExist(err) {
		if err2 := os.Mkdir(s.OutputDirectory, 0750); err2 != nil {
			return fmt.Errorf("error creating output directory: %w", err)
		}
	}
	outputFilePath := fmt.Sprintf("%s/%s", s.OutputDirectory, s.OutputFilename)
	outputFilePath = filepath.Clean(outputFilePath)
	jsonFile, err := os.Create(outputFilePath)
	if err != nil {
		return fmt.Errorf("error creating file %v: %v", outputFilePath, err)
	}
	jsonWriter := io.Writer(jsonFile)
	encoder := json.NewEncoder(jsonWriter)
	encoder.SetIndent("", " ")

	err = s.handleAvMapData()
	if err != nil {
		return fmt.Errorf("failed to update avmap data, err: %w", err)
	}

	err = encoder.Encode(s.fullReport)
	if err != nil {
		return fmt.Errorf("error encoding: %w", err)
	}

	slog.Info("successfully saved report file", "outputFile", outputFilePath)
	return nil
}

func (s *Summarizer) loadVersionMapping() error {
	configFileName := fmt.Sprintf("%s/%s", s.ControlsDirectory, ConfigFilename)
	v := viper.New()
	v.SetConfigFile(configFileName)
	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("error reading in config file: %w", err)
	}

	kubeToBenchmarkMap := v.GetStringMapString(VersionMappingKey)
	if len(kubeToBenchmarkMap) == 0 {
		return fmt.Errorf("config file is missing '%v' section", VersionMappingKey)
	}
	slog.Debug("version mapping key-values", VersionMappingKey, kubeToBenchmarkMap)
	s.kubeToBenchmarkMap = kubeToBenchmarkMap
	slog.Info("Version mapping CONFIG", "map", kubeToBenchmarkMap)
	return nil
}

func (s *Summarizer) loadTargetMapping() error {
	//configTargetFileName := fmt.Sprintf("/home/dhruv/go/src/github.com/rancher/security-scan/package/cfg/%s", ConfigFilename)
	configFileName := fmt.Sprintf("%s/%s", s.ControlsDirectory, ConfigFilename)
	v := viper.New()
	v.SetConfigFile(configFileName)
	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("error reading in config file: %w", err)
	}

	BenchmarkToConfigMap := v.GetStringMapStringSlice(TargetMappingKey)
	if BenchmarkToConfigMap == nil || (len(BenchmarkToConfigMap) == 0) {
		return fmt.Errorf("config file is missing '%v' section", TargetMappingKey)
	}

	slog.Debug("Target mapping", TargetMappingKey, BenchmarkToConfigMap)
	s.BenchmarkToConfigMap = BenchmarkToConfigMap
	slog.Info("Target mapping CONFIG", "map", BenchmarkToConfigMap)
	return nil
}

func (s *Summarizer) loadControlsFromFile(filePath string) (*kb.Controls, error) {
	controls := &kb.Controls{}
	filePath = filepath.Clean(filePath)
	fileContents, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("error reading file %+v: %v", filePath, err)
	}
	if err := yaml.Unmarshal(fileContents, controls); err != nil {
		return nil, fmt.Errorf("error unmarshalling master controls file: %w", err)
	}
	slog.Debug("controls from file", "filePath", filePath, "controls", controls)
	return controls, nil
}

func getResultsFileNodeTypeMapping() map[string]NodeType {
	return map[string]NodeType{
		MasterResultsFilename:       NodeTypeMaster,
		EtcdResultsFilename:         NodeTypeEtcd,
		NodeResultsFilename:         NodeTypeNode,
		ControlPlaneResultsFilename: NodeTypeNone,
		PoliciesResultsFilename:     NodeTypeNone,
	}
}

func (s *Summarizer) getControlsFilePath(filename string) string {
	return fmt.Sprintf("%s/%s/%s", s.ControlsDirectory, s.BenchmarkVersion, filename)
}

func (s *Summarizer) getNodeTypeControlsFileMapping() map[string]NodeType {
	var filepaths = make(map[string]NodeType)
	requiredFiles := s.BenchmarkToConfigMap[s.BenchmarkVersion]
	for _, f := range requiredFiles {

		if FilePathNodeTypeMaster == f {
			FileName := s.getControlsFilePath(MasterControlsFilename)
			filepaths[FileName] = NodeTypeMaster
			continue
		} else if FilePathNodeTypeEtcd == f {
			FileName := s.getControlsFilePath(EtcdControlsFilename)
			filepaths[FileName] = NodeTypeEtcd
			continue
		} else if FilePathNodeTypeNode == f {
			FileName := s.getControlsFilePath(NodeControlsFilename)
			filepaths[FileName] = NodeTypeNode
			continue
		} else {
			FileName := s.getControlsFilePath(fmt.Sprintf("%s.yaml", f))
			filepaths[FileName] = NodeTypeNone
			continue
		}
	}
	return filepaths
}

func (s *Summarizer) loadControls() error {
	var ok bool
	controlsFiles := s.getNodeTypeControlsFileMapping()

	var groupWrappers []*GroupWrapper
	for controlsFile, nodeType := range controlsFiles {
		s.nodeSeen[nodeType] = map[string]bool{}
		controls, err := s.loadControlsFromFile(controlsFile)
		if err != nil {
			slog.Error("error loading controls from file %s: %v", controlsFile, err)
			continue
		}
		for _, g := range controls.Groups {
			var gw *GroupWrapper
			if gw, ok = s.groupWrappersMap[g.ID]; !ok {
				gw = getGroupWrapper(g)
				groupWrappers = append(groupWrappers, gw)
				s.groupWrappersMap[g.ID] = gw
			}
			for _, check := range g.Checks {
				if check.Type == CheckTypeSkip {
					check.State = NA
				}
				if msg, ok := s.notApplicable[check.ID]; ok {
					check.State = NA
					check.Remediation = msg
				} else if msg, ok := s.defaultSkip[check.ID]; ok {
					check.State = SKIP
					check.Remediation = msg
				}
				if cw, ok := s.checkWrappersMaps[check.ID]; !ok {
					s.fullReport.Total++
					c := getCheckWrapper(check)
					c.NodeType = []NodeType{nodeType}
					gw.CheckWrappers = append(gw.CheckWrappers, c)
					s.checkWrappersMaps[check.ID] = c
				} else {
					cw.NodeType = append(cw.NodeType, nodeType)
				}
			}
		}
	}

	sort.Slice(groupWrappers, func(i, j int) bool {
		return groupWrappers[i].ID < groupWrappers[j].ID
	})
	s.fullReport.GroupWrappers = groupWrappers
	slog.Debug("summary stats",
		"groups loaded", len(s.fullReport.GroupWrappers),
		"controls loaded", s.fullReport.Total)
	return nil
}

func getGroupWrapper(group *kb.Group) *GroupWrapper {
	return &GroupWrapper{
		ID:            group.ID,
		Text:          group.Text,
		CheckWrappers: []*CheckWrapper{},
	}
}

func getCheckWrapper(check *kb.Check) *CheckWrapper {
	return &CheckWrapper{
		ID:          check.ID,
		Text:        check.Text,
		Type:        check.Type,
		Remediation: check.Remediation,
		Scored:      check.Scored,
		Result:      map[kb.State]map[string]bool{},
		Audit:       check.Audit,
		AuditConfig: check.AuditConfig,
		TestInfo:    check.TestInfo,
		//Commands:       check.Commands,
		//ConfigCommands: check.ConfigCommands,
		ExpectedResult: check.ExpectedResult,
	}
}

func (s *Summarizer) getNodesMapOfCheckWrapper(check *CheckWrapper) map[string]bool {
	nodeTypeSlice := check.NodeType
	// simple hack to get the count to match for empty node type
	// TODO: Modify this when a new plugin of Job type is created
	if len(nodeTypeSlice) == 1 && nodeTypeSlice[0] == NodeTypeNone {
		nodeTypeSlice = []NodeType{NodeTypeMaster}
	}
	nodes := map[string]bool{}
	for _, t := range nodeTypeSlice {
		for _, v := range s.fullReport.Nodes[t] {
			nodes[v] = true
		}
	}
	return nodes
}

func (s *Summarizer) getMissingNodesMapOfCheckWrapper(check *CheckWrapper, nodes map[string]bool) []string {
	allNodes := map[string]bool{}
	for _, nodeType := range check.NodeType {
		for _, v := range s.fullReport.Nodes[nodeType] {
			allNodes[v] = true
		}
	}
	for n := range nodes {
		delete(allNodes, n)
	}
	slog.Debug("missing nodes", "ID", check.ID, "nodes", allNodes)
	var missingNodes []string
	for k := range allNodes {
		missingNodes = append(missingNodes, k)
	}
	return missingNodes
}

func (s *Summarizer) markSkipped(cw *CheckWrapper) {
	cw.State = Skip
	s.fullReport.Skip++
}

func (s *Summarizer) markNotApplicable(cw *CheckWrapper) {
	cw.State = NotApplicable
	s.fullReport.NotApplicable++
}

// Logic:
//   - If a check has a non-PASS state on any host, the check is considered mixed.
//     Nodes will list the ones where the check has failed.
//   - If a check has all pass, then nodes is empty. All nodes in that host type have passed.
//   - If a check has all fail, then nodes is empty. All nodes in that host type have failed.
//   - If a check is skipped, then nodes is empty.
func (s *Summarizer) runFinalPassOnCheckWrapper(cw *CheckWrapper) {
	//copy over the actual result info of the test after running the scan
	s.copyDataFromResults(cw)
	nodesMap := s.getNodesMapOfCheckWrapper(cw)
	nodeCount := len(nodesMap)
	slog.Debug("final pass on check wrapper", "id", cw.ID, "nodeCount", nodeCount)
	if len(cw.Result) == 1 {
		if _, ok := cw.Result[NA]; ok {
			s.markNotApplicable(cw)
			return
		}
		if _, ok := cw.Result[kb.FAIL]; ok {
			if len(cw.Result[kb.FAIL]) == nodeCount {
				cw.State = Fail
				s.fullReport.Fail++
			} else {
				cw.State = Mixed
				s.fullReport.Fail++
				cw.Nodes = s.getMissingNodesMapOfCheckWrapper(cw, cw.Result[kb.FAIL])
			}
			return
		}
		if _, ok := cw.Result[kb.PASS]; ok {
			if len(cw.Result[kb.PASS]) == nodeCount {
				cw.State = Pass
				s.fullReport.Pass++
			} else {
				cw.State = Mixed
				s.fullReport.Fail++
				cw.Nodes = s.getMissingNodesMapOfCheckWrapper(cw, cw.Result[kb.PASS])
			}
			return
		}
		if _, ok := cw.Result[SKIP]; ok {
			if len(cw.Result[SKIP]) == nodeCount {
				s.markSkipped(cw)
			} else {
				cw.State = Mixed
				s.fullReport.Fail++
				cw.Nodes = s.getMissingNodesMapOfCheckWrapper(cw, cw.Result[SKIP])
			}
			return
		}
		if _, ok := cw.Result[kb.WARN]; ok {
			if len(cw.Result[kb.WARN]) == nodeCount {
				cw.State = Warn
				s.fullReport.Warn++
			} else {
				cw.State = Mixed
				s.fullReport.Warn++
				cw.Nodes = s.getMissingNodesMapOfCheckWrapper(cw, cw.Result[kb.WARN])
			}
			return
		}
		for k := range cw.Result {
			if len(cw.Result[k]) == nodeCount {
				cw.State = Fail
				s.fullReport.Fail++
				cw.Result[k] = nil
			} else {
				cw.State = Mixed
				s.fullReport.Fail++
				cw.Nodes = s.getMissingNodesMapOfCheckWrapper(cw, cw.Result[k])
			}
		}
		return
	}
	s.fullReport.Fail++
	cw.State = Mixed
	for k := range cw.Result {
		if k == kb.PASS {
			continue
		}
		for n := range cw.Result[k] {
			cw.Nodes = append(cw.Nodes, n)
		}
	}
}

func (s *Summarizer) copyDataFromResults(cw *CheckWrapper) {
	checkFromResults := s.checkWrappersMaps[cw.ID]
	if checkFromResults == nil {
		return
	}
	cw.Audit = checkFromResults.Audit
	cw.AuditConfig = checkFromResults.AuditConfig
	cw.ActualValueNodeMap = checkFromResults.ActualValueNodeMap
	cw.ExpectedResult = checkFromResults.ExpectedResult
	cw.Remediation = checkFromResults.Remediation
	cw.TestInfo = checkFromResults.TestInfo
}

// Check if all master nodes explicitly report that embedded etcd is disabled
func (s *Summarizer) etcdNotApplicable() bool {
	masters := s.fullReport.Nodes[NodeTypeMaster]
	if len(masters) == 0 || len(s.fullReport.Nodes[NodeTypeEtcd]) != 0 {
		return false
	}
	for _, host := range masters {
		embedded := s.targetFactsMap[host].EmbeddedEtcd
		if embedded == nil || *embedded {
			return false
		}
	}
	return true
}

func (s *Summarizer) runFinalPass() error {
	slog.Debug("running final pass")
	s.fullReport.Version = s.BenchmarkVersion
	etcdNotApplicable := s.etcdNotApplicable()
	groups := s.fullReport.GroupWrappers
	for _, group := range groups {
		for _, cw := range group.CheckWrappers {
			slog.Debug("before final pass on check")
			slog.Debug("checkWrapper", "data", cw)
			noResults := len(cw.Result) == 0
			switch {
			case noResults && s.userSkip[cw.ID]:
				s.markSkipped(cw)
			case noResults && etcdNotApplicable && len(cw.NodeType) == 1 && cw.NodeType[0] == NodeTypeEtcd:
				s.markNotApplicable(cw)
			default:
				s.runFinalPassOnCheckWrapper(cw)
			}
			slog.Debug("after final pass on check")
			slog.Debug("checkWrapper", "data", cw)
		}
	}

	return nil
}

func (s *Summarizer) Summarize() error {
	slog.Info("summarize")

	// Walk through the host folders
	hostsDir, err := os.ReadDir(s.InputDirectory)
	if err != nil {
		return fmt.Errorf("error listing directory: %w", err)
	}

	for _, hostDir := range hostsDir {
		if !hostDir.IsDir() {
			continue
		}
		hostname := hostDir.Name()
		slog.Debug("hostDir loop", "hostname", hostname)

		// Check for errors before proceeding
		errorLogFile := fmt.Sprintf("%s/%s/%s", s.InputDirectory, hostname, DefaultErrorLogFileName)
		errorLogFile = filepath.Clean(errorLogFile)
		if _, err := os.Stat(errorLogFile); err == nil {
			data, err := os.ReadFile(errorLogFile)
			if err != nil {
				return fmt.Errorf("error reading file %v: %v", errorLogFile, err)
			}
			// error.log file gets created due to redirection, hence check if not empty
			if len(data) > 0 {
				slog.Info("found error file")
				return fmt.Errorf("%v", string(data))
			}
			slog.Info("found empty error log file: %v for host: %v, ignoring", DefaultErrorLogFileName, hostname)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("unexpected error finding file %v: %v", errorLogFile, err)
		}

		if err := s.summarizeForHost(hostname); err != nil {
			return fmt.Errorf("error summarizeForHost %v: %v", hostname, err)
		}
	}

	slog.Debug("--- before final pass")
	_ = s.printReport()
	if err := s.runFinalPass(); err != nil {
		return fmt.Errorf("error running final pass on the report: %w", err)
	}
	slog.Debug("--- after final pass")
	_ = s.printReport()
	return s.save()
}

func (s *Summarizer) printReport() error {
	slog.Debug("printing report")

	for _, gw := range s.fullReport.GroupWrappers {
		for _, cw := range gw.CheckWrappers {
			slog.Debug("checkWrapper", "data", cw)
		}
	}

	b, err := json.MarshalIndent(s.fullReport, "", " ")
	if err != nil {
		return fmt.Errorf("error marshalling report: %s", err.Error())
	}

	slog.Debug("json txt", "data", b)
	return nil
}

// handleAvMapData sets ActualValueMapData field for the fullReport and also set ActualValueNodeMap to nil for each CheckWrapper
// in the report.
func (s *Summarizer) handleAvMapData() error {
	err := s.setFullReportActualValueMapData()
	if err != nil {
		return fmt.Errorf("failed to set actualValueMapData, err: %w", err)
	}

	// because of ActualValueNodeMap values the size of clusterscan report was exceeding the 1 MB limit for large clusters
	// so this data is aggregated for all the checks and then set to ActualValueMapData field of the report after compression.
	// and ActualValueNodeMap is set to nil for each check wrapper.
	s.resetAvmapPerCheck()

	return nil
}

// setFullReportActualValueMapData sets ActualValueMapData field for the fullReport
func (s *Summarizer) setFullReportActualValueMapData() error {
	avgroups := mapGroupWrappersToActualValueGroups(s.fullReport.GroupWrappers)

	jsonData, err := json.Marshal(avgroups)
	if err != nil {
		return fmt.Errorf("error encoding avgroups: %w", err)
	}

	var buf bytes.Buffer
	gzipWriter := gzip.NewWriter(&buf)

	_, err = gzipWriter.Write(jsonData)
	if err != nil {
		return fmt.Errorf("error writing compressed data: %w", err)
	}

	if err := gzipWriter.Close(); err != nil {
		return fmt.Errorf("error closing gzip writer: %w", err)
	}

	compressedData := buf.Bytes()

	base64Data := base64.StdEncoding.EncodeToString(compressedData)
	s.fullReport.ActualValueMapData = base64Data

	return nil
}

func mapGroupWrappersToActualValueGroups(grpWrappers []*GroupWrapper) []*ActualValueGroup {
	avgroups := make([]*ActualValueGroup, len(grpWrappers))

	for gwIdx, gw := range grpWrappers {
		avchecks := make([]*ActualValueCheck, len(gw.CheckWrappers))

		for cwIdx, cw := range gw.CheckWrappers {

			avchecks[cwIdx] = &ActualValueCheck{
				ID:                 cw.ID,
				Text:               cw.Text,
				ActualValueNodeMap: make(map[string]string, len(cw.ActualValueNodeMap)),
			}

			for k, v := range cw.ActualValueNodeMap {
				avchecks[cwIdx].ActualValueNodeMap[k] = v
			}

		}

		avgroups[gwIdx] = &ActualValueGroup{
			ID:                gw.ID,
			Text:              gw.Text,
			ActualValueChecks: avchecks,
		}
	}

	return avgroups
}

// resetAvmapPerCheck sets the ActualValueNodeMap to nil for each CheckWrapper in the fullReport
func (s *Summarizer) resetAvmapPerCheck() {
	for _, gw := range s.fullReport.GroupWrappers {
		for _, cw := range gw.CheckWrappers {
			cw.ActualValueNodeMap = nil
		}
	}
}
