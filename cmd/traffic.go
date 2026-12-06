package cmd

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/wyx2685/v2node/common/trafficjournal"
	"github.com/wyx2685/v2node/conf"
)

var trafficConfig string
var trafficNodeID int
var trafficAPIHost string
var trafficBatchID string
var trafficDecision string
var trafficConfirmed bool

var trafficCommand = &cobra.Command{Use: "traffic", Short: "Inspect or reconcile unconfirmed traffic"}

var trafficListCommand = &cobra.Command{
	Use:   "list",
	Short: "List unconfirmed legacy traffic batches",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		journal, err := openTrafficJournal()
		if err != nil {
			return err
		}
		defer journal.Close()
		batches, err := journal.ListUnconfirmed()
		if err != nil {
			return err
		}
		type entry struct {
			ID      string          `json:"batch_id"`
			Created int64           `json:"created_at"`
			Traffic json.RawMessage `json:"traffic"`
		}
		items := make([]entry, 0, len(batches))
		for _, batch := range batches {
			items = append(items, entry{ID: batch.ID, Created: batch.Created, Traffic: batch.Body})
		}
		data, err := json.MarshalIndent(items, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return err
	},
}

var trafficResolveCommand = &cobra.Command{
	Use:   "resolve",
	Short: "Resolve one manually verified legacy traffic batch",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if !trafficConfirmed || trafficBatchID == "" || (trafficDecision != "applied" && trafficDecision != "retry") {
			return errors.New("provide --batch, --decision applied|retry, and --confirm after checking the panel")
		}
		journal, err := openTrafficJournal()
		if err != nil {
			return err
		}
		defer journal.Close()
		if err := journal.ResolveUnconfirmed(trafficBatchID, trafficDecision == "retry"); err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "Traffic batch reconciliation recorded.")
		return err
	},
}

func openTrafficJournal() (*trafficjournal.Journal, error) {
	config := conf.New()
	if err := config.LoadFromPath(trafficConfig); err != nil {
		return nil, err
	}
	var selected *conf.NodeConfig
	for i := range config.NodeConfigs {
		node := &config.NodeConfigs[i]
		if node.NodeID != trafficNodeID || (trafficAPIHost != "" && node.APIHost != trafficAPIHost) {
			continue
		}
		if selected != nil {
			return nil, errors.New("multiple matching nodes; specify --api-host")
		}
		selected = node
	}
	if selected == nil {
		return nil, errors.New("node was not found in the configuration")
	}
	journal, err := trafficjournal.Open(selected.TrafficCacheDir, selected.APIHost, selected.NodeID)
	if err != nil {
		return nil, fmt.Errorf("open traffic journal (stop v2node first): %w", err)
	}
	return journal, nil
}

func init() {
	trafficCommand.PersistentFlags().StringVarP(&trafficConfig, "config", "c", "/etc/v2node/config.json", "configuration file")
	trafficCommand.PersistentFlags().IntVar(&trafficNodeID, "node", 0, "node ID")
	trafficCommand.PersistentFlags().StringVar(&trafficAPIHost, "api-host", "", "panel URL when node IDs are shared")
	_ = trafficCommand.MarkPersistentFlagRequired("node")
	trafficResolveCommand.Flags().StringVar(&trafficBatchID, "batch", "", "batch ID")
	trafficResolveCommand.Flags().StringVar(&trafficDecision, "decision", "", "applied or retry")
	trafficResolveCommand.Flags().BoolVar(&trafficConfirmed, "confirm", false, "confirm that the panel has been checked")
	trafficCommand.AddCommand(trafficListCommand, trafficResolveCommand)
	command.AddCommand(trafficCommand)
}
