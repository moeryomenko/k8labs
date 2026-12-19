package plan

import (
	"errors"
	"fmt"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
)

type QuotaCellStatus struct {
	CellID            string                    `json:"cell_id"`
	ObserverDirectory string                    `json:"observer_directory"`
	Observers         []evidence.ObserverStatus `json:"observers"`
}

// ValidateQuotaBlock checks a single block's directory and observer status
// identities. It does not verify artifacts, provenance or live execution.
func ValidateQuotaBlock(design FactorialPreview, blockID string, statuses []QuotaCellStatus) error {
	if design.Protocol == nil || len(design.Protocol.Observers) == 0 {
		return errors.New("missing observer requirements")
	}

	block, err := findQuotaBlock(design.Blocks, blockID)
	if err != nil {
		return err
	}

	if block == nil || len(block.OrderedCells) != 12 || len(statuses) != 12 {
		return errors.New("quota block must have 12 cells and statuses")
	}

	byID, err := indexQuotaStatuses(statuses)
	if err != nil {
		return err
	}

	return validateQuotaCellStatuses(design, block, byID)
}

func findQuotaBlock(blocks []FactorialBlock, blockID string) (*FactorialBlock, error) {
	var block *FactorialBlock

	for i := range blocks {
		if blocks[i].ID == blockID {
			if block != nil {
				return nil, errors.New("duplicate block")
			}

			block = &blocks[i]
		}
	}

	return block, nil
}

func indexQuotaStatuses(statuses []QuotaCellStatus) (map[string]QuotaCellStatus, error) {
	byID := make(map[string]QuotaCellStatus)
	for _, status := range statuses {
		if _, ok := byID[status.CellID]; ok {
			return nil, errors.New("duplicate cell status")
		}

		byID[status.CellID] = status
	}

	return byID, nil
}

func validateQuotaCellStatuses(design FactorialPreview, block *FactorialBlock, byID map[string]QuotaCellStatus) error {
	directories := make(map[string]bool)

	for _, cell := range block.OrderedCells {
		status, ok := byID[cell.ID]
		if !ok || cell.ObserverDirectory == "" || status.ObserverDirectory != cell.ObserverDirectory ||
			directories[cell.ObserverDirectory] {
			return fmt.Errorf("invalid observer directory for %s", cell.ID)
		}

		directories[cell.ObserverDirectory] = true
		if err := validateQuotaObservers(design, cell, status); err != nil {
			return err
		}
	}

	return nil
}

func validateQuotaObservers(design FactorialPreview, cell FactorialCell, status QuotaCellStatus) error {
	observed := make(map[string]bool)
	for _, observer := range status.Observers {
		if observer.Name == "" || observed[observer.Name] || !observer.Complete || observer.LostEvents != 0 {
			return fmt.Errorf("invalid observer status for %s", cell.ID)
		}

		observed[observer.Name] = true
	}

	for _, observer := range design.Protocol.Observers {
		if observer.Required && !observed[observer.Name] {
			return fmt.Errorf("missing observer %s for %s", observer.Name, cell.ID)
		}
	}

	return nil
}
