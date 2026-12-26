package summarizer

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	testAvNodeMap1 = map[string]string{
		"node1": "permission=644",
		"node2": "permission=640",
		"node3": "permission=600",
	}

	testAvNodeMap2 = map[string]string{
		"node1": "testvalue",
		"node2": "testvalue1",
		"node3": "testvalue2",
	}

	testAvNodeMap3 = map[string]string{
		"node1": "true",
		"node2": "false",
		"node3": "true",
	}
)

func TestSummarizer_summarizeForHost(t *testing.T) {
	s := Summarizer{InputDirectory: t.TempDir()}
	hostDir := filepath.Join(s.InputDirectory, "node1")
	require.NoError(t, os.Mkdir(hostDir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, TargetFactsFilename), []byte("{"), 0600))

	var syntaxErr *json.SyntaxError
	require.ErrorAs(t, s.summarizeForHost("node1"), &syntaxErr)
}

func TestSummarizer_etcdNotApplicable(t *testing.T) {
	masters := []string{"node1", "node2"}
	noEtcd := targetFacts{EmbeddedEtcd: new(false)}
	withEtcd := targetFacts{EmbeddedEtcd: new(true)}
	allDisabled := map[string]targetFacts{"node1": noEtcd, "node2": noEtcd}

	for _, tt := range []struct {
		name    string
		masters []string
		etcd    []string
		facts   map[string]targetFacts
		want    bool
	}{
		{name: "all masters report no embedded etcd", masters: masters, facts: allDisabled, want: true},
		{name: "one master reports no facts", masters: masters, facts: map[string]targetFacts{"node1": noEtcd}},
		{name: "one master reports embedded etcd", masters: masters, facts: map[string]targetFacts{"node1": noEtcd, "node2": withEtcd}},
		{name: "etcd on another node", masters: masters, etcd: []string{"node3"}, facts: allDisabled},
		{name: "no masters"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := Summarizer{
				fullReport: &SummarizedReport{Nodes: map[NodeType][]string{
					NodeTypeMaster: tt.masters,
					NodeTypeEtcd:   tt.etcd,
				}},
				targetFactsMap: tt.facts,
			}
			assert.Equal(t, tt.want, s.etcdNotApplicable())
		})
	}
}

func TestSummarizer_runFinalPass(t *testing.T) {
	setup := func() (*Summarizer, *CheckWrapper) {
		check := &CheckWrapper{ID: "2.1", NodeType: []NodeType{NodeTypeEtcd}}
		group := &GroupWrapper{CheckWrappers: []*CheckWrapper{check}}
		s := &Summarizer{
			fullReport: &SummarizedReport{GroupWrappers: []*GroupWrapper{group}},
			userSkip:   map[string]bool{},
		}
		return s, check
	}

	t.Run("explicitly skipped", func(t *testing.T) {
		s, check := setup()
		s.userSkip[check.ID] = true

		require.NoError(t, s.runFinalPass())
		assert.Equal(t, Skip, check.State)
		assert.Equal(t, 1, s.fullReport.Skip)
		assert.Equal(t, 0, s.fullReport.Fail)
	})

	t.Run("not skipped", func(t *testing.T) {
		s, check := setup()

		require.NoError(t, s.runFinalPass())
		assert.Equal(t, Mixed, check.State)
		assert.Equal(t, 0, s.fullReport.Skip)
		assert.Equal(t, 1, s.fullReport.Fail)
	})

	t.Run("explicit skip takes precedence over not applicable", func(t *testing.T) {
		s, check := setup()
		s.fullReport.Nodes = map[NodeType][]string{NodeTypeMaster: {"node1"}}
		s.targetFactsMap = map[string]targetFacts{"node1": {EmbeddedEtcd: new(false)}}
		s.userSkip[check.ID] = true
		other := &CheckWrapper{ID: "2.2", NodeType: []NodeType{NodeTypeEtcd}}
		s.fullReport.GroupWrappers[0].CheckWrappers = []*CheckWrapper{check, other}

		require.NoError(t, s.runFinalPass())
		assert.Equal(t, Skip, check.State)
		assert.Equal(t, NotApplicable, other.State)
		assert.Equal(t, 1, s.fullReport.Skip)
		assert.Equal(t, 1, s.fullReport.NotApplicable)
		assert.Zero(t, s.fullReport.Fail)
	})
}

func TestSummarizer_handleAvMapData(t *testing.T) {
	gwTestData, err := getGroupWrappersTestData()
	require.Nil(t, err, "error while getting groupwrappers test data")

	avGroupsTestData, err := getAvGroupTestData()
	require.Nil(t, err, "error while getting avgroups test data")

	s := Summarizer{
		fullReport: &SummarizedReport{
			GroupWrappers: gwTestData,
		},
	}

	err = s.handleAvMapData()
	require.Nil(t, err, "failed to update ActualValueMapData for fullReport")

	require.NotEmpty(t, s.fullReport.ActualValueMapData, "empty actualValueMapData found")

	compressedAvMapData, err := base64.StdEncoding.DecodeString(s.fullReport.ActualValueMapData)
	require.Nil(t, err, "error while decoding ActualValueMapData")
	require.NotNil(t, compressedAvMapData, "compressed ActualValueMapData should not be empty")

	r, err := gzip.NewReader(bytes.NewBuffer(compressedAvMapData))
	require.Nil(t, err, "error while reading compressed avMapData")
	defer func() {
		if err := r.Close(); err != nil {
			t.Errorf("failed to close gzip reader: %v", err)
		}
	}()

	avgroupsJSON, err := io.ReadAll(r)
	require.Nil(t, err, "error while reading avMapData json")

	expectedAvGroupsJSON, err := json.Marshal(avGroupsTestData)
	require.Nil(t, err, "error while encoding expected avgroups data")

	// verify ActualValueMapData
	require.Equal(t, string(expectedAvGroupsJSON), string(avgroupsJSON), "avmapData is not correctly encoded")

	// check if ActualValueNodeMap is set to nil for each check
	for _, gw := range s.fullReport.GroupWrappers {
		for _, cw := range gw.CheckWrappers {
			require.Nil(t, cw.ActualValueNodeMap, nil, "ActualValueNodeMap is not set to nil for the check")
		}
	}
}

func TestMapGroupWrappersToActualValueGroups(t *testing.T) {
	gwTestData, err := getGroupWrappersTestData()
	require.Nil(t, err, "error while getting groupwrappers test data")

	avGroupsTestData, err := getAvGroupTestData()
	require.Nil(t, err, "error while getting avgroups test data")

	avgroups := mapGroupWrappersToActualValueGroups(gwTestData)
	avgroupsJSON, err := json.Marshal(avgroups)
	require.Nil(t, err, "error while encoding avgroups data")

	expectedAvGroupsJSON, err := json.Marshal(avGroupsTestData)
	require.Nil(t, err, "error while encoding expected avgroups data")

	assert.EqualValues(t, string(expectedAvGroupsJSON), string(avgroupsJSON), "GroupWrappers are not correctly mapped to ActualValueGroups")
}

func getGroupWrappersTestData() ([]*GroupWrapper, error) {
	groupWrappersTestData := []*GroupWrapper{
		{
			ID:   "1.1",
			Text: "Checks for group 1.1",
			CheckWrappers: []*CheckWrapper{
				{
					ID:                 "1.1.1",
					Text:               "Check 1.1.1",
					ActualValueNodeMap: testAvNodeMap1,
				},
				{
					ID:                 "1.1.2",
					Text:               "Check 1.1.2",
					ActualValueNodeMap: testAvNodeMap2,
				},
			},
		},
		{
			ID:   "1.2",
			Text: "Checks for group 1.2",
			CheckWrappers: []*CheckWrapper{
				{
					ID:                 "1.2.1",
					Text:               "Check 1.2.1",
					ActualValueNodeMap: testAvNodeMap2,
				},
			},
		},
		{
			ID:   "2.1",
			Text: "Checks for group 2.1",
			CheckWrappers: []*CheckWrapper{
				{
					ID:                 "2.1.1",
					Text:               "Check 2.1.1",
					ActualValueNodeMap: testAvNodeMap2,
				},
			},
		},
		{
			ID:   "3.1",
			Text: "Checks for group 2.2",
			CheckWrappers: []*CheckWrapper{
				{
					ID:                 "3.2",
					Text:               "Check 3.1",
					ActualValueNodeMap: testAvNodeMap3,
				},
			},
		},
	}

	groupWrappersTestDataJSON, err := json.Marshal(groupWrappersTestData)
	if err != nil {
		return nil, fmt.Errorf("error while json encoding group wrappers test data: %w", err)
	}

	testData := []*GroupWrapper{}

	err = json.Unmarshal(groupWrappersTestDataJSON, &testData)
	if err != nil {
		return nil, fmt.Errorf("error while json decoding group wrappers test data: %w", err)
	}

	return testData, nil
}

func getAvGroupTestData() ([]*ActualValueGroup, error) {
	avGroupsTestData := []*ActualValueGroup{
		{
			ID:   "1.1",
			Text: "Checks for group 1.1",
			ActualValueChecks: []*ActualValueCheck{
				{
					ID:                 "1.1.1",
					Text:               "Check 1.1.1",
					ActualValueNodeMap: testAvNodeMap1,
				},
				{
					ID:                 "1.1.2",
					Text:               "Check 1.1.2",
					ActualValueNodeMap: testAvNodeMap2,
				},
			},
		},
		{
			ID:   "1.2",
			Text: "Checks for group 1.2",
			ActualValueChecks: []*ActualValueCheck{
				{
					ID:                 "1.2.1",
					Text:               "Check 1.2.1",
					ActualValueNodeMap: testAvNodeMap2,
				},
			},
		},
		{
			ID:   "2.1",
			Text: "Checks for group 2.1",
			ActualValueChecks: []*ActualValueCheck{
				{
					ID:                 "2.1.1",
					Text:               "Check 2.1.1",
					ActualValueNodeMap: testAvNodeMap2,
				},
			},
		},
		{
			ID:   "3.1",
			Text: "Checks for group 2.2",
			ActualValueChecks: []*ActualValueCheck{
				{
					ID:                 "3.2",
					Text:               "Check 3.1",
					ActualValueNodeMap: testAvNodeMap3,
				},
			},
		},
	}

	groupWrappersTestDataJSON, err := json.Marshal(avGroupsTestData)
	if err != nil {
		return nil, fmt.Errorf("error while json encoding group wrappers test data: %w", err)
	}

	testData := []*ActualValueGroup{}

	err = json.Unmarshal(groupWrappersTestDataJSON, &testData)
	if err != nil {
		return nil, fmt.Errorf("error while json decoding group wrappers test data: %w", err)
	}

	return testData, nil
}
