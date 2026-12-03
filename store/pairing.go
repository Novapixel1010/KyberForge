package store

import (
	"context"
	"database/sql"
	"errors"
)

// PairingToken tracks a node onboarding attempt.
type PairingToken struct {
	ID           string `json:"id"`
	TokenHash    string `json:"-"`
	NameHint     string `json:"name_hint"`
	RepairNode   string `json:"repair_node"`
	TransferMode string `json:"transfer_mode"`
	Status       string `json:"status"`
	NodeID       string `json:"node_id"`
	Message      string `json:"message"`
	CreatedTS    int64  `json:"created_ts"`
	ExpiresTS    int64  `json:"expires_ts"`
	HandshakeTS  int64  `json:"handshake_ts"`
	VerifiedTS   int64  `json:"verified_ts"`
}

const pairCols = `id, token_hash, name_hint, repair_node, status, node_id, message, created_ts, expires_ts, handshake_ts, verified_ts, transfer_mode`

func scanPair(row interface{ Scan(...any) error }) (*PairingToken, error) {
	var p PairingToken
	err := row.Scan(&p.ID, &p.TokenHash, &p.NameHint, &p.RepairNode, &p.Status, &p.NodeID, &p.Message, &p.CreatedTS, &p.ExpiresTS, &p.HandshakeTS, &p.VerifiedTS, &p.TransferMode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if p.Status == "pending" && now() > p.ExpiresTS {
		p.Status = "expired"
	}
	return &p, nil
}

// CreatePairing stores a new pairing token.
func (s *Store) CreatePairing(ctx context.Context, p *PairingToken) error {
	p.CreatedTS = now()
	p.Status = "pending"
	if !ValidTransferMode(p.TransferMode) {
		p.TransferMode = TransferNetwork
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO pairing_tokens(id, token_hash, name_hint, repair_node, status, created_ts, expires_ts, transfer_mode) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.TokenHash, p.NameHint, p.RepairNode, p.Status, p.CreatedTS, p.ExpiresTS, p.TransferMode)
	return err
}

// GetPairing fetches a pairing by its public id.
func (s *Store) GetPairing(ctx context.Context, id string) (*PairingToken, error) {
	return scanPair(s.db.QueryRowContext(ctx, `SELECT `+pairCols+` FROM pairing_tokens WHERE id = ?`, id))
}

// GetPairingByHash fetches a pairing by the hash of its secret token.
func (s *Store) GetPairingByHash(ctx context.Context, hash string) (*PairingToken, error) {
	return scanPair(s.db.QueryRowContext(ctx, `SELECT `+pairCols+` FROM pairing_tokens WHERE token_hash = ?`, hash))
}

// UpdatePairing advances the pairing state machine.
func (s *Store) UpdatePairing(ctx context.Context, id, status, nodeID, message string) error {
	t := now()
	_, err := s.db.ExecContext(ctx, `UPDATE pairing_tokens SET status = ?, node_id = CASE WHEN ? != '' THEN ? ELSE node_id END, message = ?,
		handshake_ts = CASE WHEN ? = 'handshake' THEN ? ELSE handshake_ts END,
		verified_ts  = CASE WHEN ? = 'verified' THEN ? ELSE verified_ts END
		WHERE id = ?`, status, nodeID, nodeID, message, status, t, status, t, id)
	return err
}

// MarkNodeVerified marks the pairing that produced nodeID as verified (first heartbeat).
func (s *Store) MarkNodeVerified(ctx context.Context, nodeID string) error {
	t := now()
	_, err := s.db.ExecContext(ctx, `UPDATE pairing_tokens SET status = 'verified', verified_ts = ?, message = 'first heartbeat received' WHERE node_id = ? AND status = 'handshake'`, t, nodeID)
	return err
}

// PrunePairings deletes old pairing records.
func (s *Store) PrunePairings(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pairing_tokens WHERE expires_ts < ?`, now()-86400)
	return err
}
