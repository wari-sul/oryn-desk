package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wari-sul/oryn-desk/internal/store"
)

var (
	ErrValidation       = errors.New("knowledge: validation")
	ErrNotFound         = errors.New("knowledge: not found")
	ErrPropertyArchived = errors.New("knowledge: property archived")
	ErrTooManySections  = errors.New("knowledge: too many sections")
)

const (
	MaxSectionTitleRunes   = 200
	MaxSectionBodyRunes    = 20000
	MaxSectionsPerProperty = 200
	sectionColumns         = `id, property_id, title, free_text, visibility, position, created_at, updated_at`
)

// Section is one host-managed knowledge section for a property. Body is the
// free-text column; visibility host keeps it out of every AI prompt.
type Section struct {
	ID         uuid.UUID
	PropertyID uuid.UUID
	Title      string
	Body       string
	Visibility string
	Position   int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

type CreateSectionInput struct {
	Title      string
	Body       string
	Visibility string // empty defaults to guest
	Position   *int   // nil appends after the last section
}

type UpdateSectionInput struct {
	Title      *string
	Body       *string
	Visibility *string
}

// SectionService manages per-property knowledge sections.
type SectionService interface {
	ListSections(ctx context.Context, tenantID, propertyID uuid.UUID) ([]Section, error)
	CreateSection(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, in CreateSectionInput) (Section, error)
	UpdateSection(ctx context.Context, tenantID, propertyID, sectionID, actorUserID uuid.UUID, in UpdateSectionInput) (Section, error)
	DeleteSection(ctx context.Context, tenantID, propertyID, sectionID, actorUserID uuid.UUID) error
	ReorderSections(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, orderedIDs []uuid.UUID) error
	SaveImportedSections(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, chosen []ParsedSection) ([]Section, error)
}

var _ SectionService = (*PGService)(nil)
var _ SectionService = StubService{}

func validateVisibility(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", VisibilityGuest:
		return VisibilityGuest, nil
	case VisibilityHost:
		return VisibilityHost, nil
	}
	return "", fmt.Errorf("%w: visibility %q must be guest or host", ErrValidation, v)
}

func validateSectionTitleBody(title, body string) (string, string, error) {
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	if title == "" {
		return "", "", fmt.Errorf("%w: section title must not be empty", ErrValidation)
	}
	if runeLen(title) > MaxSectionTitleRunes {
		return "", "", fmt.Errorf("%w: section title exceeds %d characters", ErrValidation, MaxSectionTitleRunes)
	}
	if body == "" {
		return "", "", fmt.Errorf("%w: section body must not be empty", ErrValidation)
	}
	if runeLen(body) > MaxSectionBodyRunes {
		return "", "", fmt.Errorf("%w: section body exceeds %d characters", ErrValidation, MaxSectionBodyRunes)
	}
	return title, body, nil
}

func scanSection(row interface{ Scan(...any) error }) (Section, error) {
	var s Section
	err := row.Scan(&s.ID, &s.PropertyID, &s.Title, &s.Body, &s.Visibility, &s.Position, &s.CreatedAt, &s.UpdatedAt)
	return s, err
}

func actorIDPtr(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func insertSectionAudit(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, actor *uuid.UUID, action, target string, meta map[string]any) error {
	raw := json.RawMessage("{}")
	if meta != nil {
		b, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		raw = b
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO audit_log (tenant_id, actor_user_id, action, target, metadata)
		VALUES ($1, $2, $3, $4, $5)`, tenantID, actor, action, target, raw)
	if err != nil {
		return fmt.Errorf("knowledge: audit %s: %w", action, err)
	}
	return nil
}

func requirePropertyExists(ctx context.Context, tx pgx.Tx, tenantID, propertyID uuid.UUID) error {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM properties WHERE tenant_id = $1 AND id = $2)`,
		tenantID, propertyID).Scan(&exists)
	if err != nil {
		return fmt.Errorf("knowledge: load property: %w", err)
	}
	if !exists {
		return fmt.Errorf("%w: property %s", ErrNotFound, propertyID)
	}
	return nil
}

func loadSectionsTx(ctx context.Context, tx pgx.Tx, tenantID, propertyID uuid.UUID) ([]Section, error) {
	rows, err := tx.Query(ctx, `
		SELECT `+sectionColumns+`
		FROM property_knowledge
		WHERE tenant_id = $1 AND property_id = $2 AND source = 'section'
		ORDER BY position ASC, created_at ASC, id ASC`, tenantID, propertyID)
	if err != nil {
		return nil, fmt.Errorf("knowledge: list sections: %w", err)
	}
	defer rows.Close()
	out := []Section{}
	for rows.Next() {
		s, err := scanSection(rows)
		if err != nil {
			return nil, fmt.Errorf("knowledge: scan section: %w", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("knowledge: list sections: %w", err)
	}
	return out, nil
}

func (s *PGService) ListSections(ctx context.Context, tenantID, propertyID uuid.UUID) ([]Section, error) {
	var out []Section
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var err error
		out, err = loadSectionsTx(ctx, tx, tenantID, propertyID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PGService) CreateSection(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, in CreateSectionInput) (Section, error) {
	title, body, err := validateSectionTitleBody(in.Title, in.Body)
	if err != nil {
		return Section{}, err
	}
	visibility, err := validateVisibility(in.Visibility)
	if err != nil {
		return Section{}, err
	}
	var created Section
	err = store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := requirePropertyExists(ctx, tx, tenantID, propertyID); err != nil {
			return err
		}
		var count int
		var maxPos int
		if err := tx.QueryRow(ctx, `
			SELECT count(*), COALESCE(max(position), 0) FROM property_knowledge
			WHERE tenant_id = $1 AND property_id = $2 AND source = 'section'`, tenantID, propertyID).Scan(&count, &maxPos); err != nil {
			return fmt.Errorf("knowledge: count sections: %w", err)
		}
		if count >= MaxSectionsPerProperty {
			return fmt.Errorf("%w: property already has %d sections", ErrTooManySections, MaxSectionsPerProperty)
		}
		pos := maxPos + 1
		if in.Position != nil {
			if *in.Position < 0 {
				return fmt.Errorf("%w: position must not be negative", ErrValidation)
			}
			pos = *in.Position
		}
		row := tx.QueryRow(ctx, `
			INSERT INTO property_knowledge (tenant_id, property_id, source, title, visibility, position, fields, free_text)
			VALUES ($1, $2, 'section', $3, $4, $5, '{}'::jsonb, $6)
			RETURNING `+sectionColumns, tenantID, propertyID, title, visibility, pos, body)
		c, err := scanSection(row)
		if err != nil {
			return fmt.Errorf("knowledge: create section: %w", err)
		}
		created = c
		return insertSectionAudit(ctx, tx, tenantID, actorIDPtr(actorUserID), "knowledge.section_created", c.ID.String(),
			map[string]any{"property_id": propertyID.String(), "visibility": visibility})
	})
	if err != nil {
		return Section{}, err
	}
	return created, nil
}

func (s *PGService) UpdateSection(ctx context.Context, tenantID, propertyID, sectionID, actorUserID uuid.UUID, in UpdateSectionInput) (Section, error) {
	var updated Section
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var cur Section
		err := tx.QueryRow(ctx, `
			SELECT `+sectionColumns+`
			FROM property_knowledge
			WHERE tenant_id = $1 AND property_id = $2 AND id = $3 AND source = 'section'`,
			tenantID, propertyID, sectionID).Scan(&cur.ID, &cur.PropertyID, &cur.Title, &cur.Body, &cur.Visibility, &cur.Position, &cur.CreatedAt, &cur.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: section %s", ErrNotFound, sectionID)
		}
		if err != nil {
			return fmt.Errorf("knowledge: load section: %w", err)
		}
		title, body, visibility := cur.Title, cur.Body, cur.Visibility
		if in.Title != nil {
			title = *in.Title
		}
		if in.Body != nil {
			body = *in.Body
		}
		if in.Visibility != nil {
			v, err := validateVisibility(*in.Visibility)
			if err != nil {
				return err
			}
			visibility = v
		}
		title, body, err = validateSectionTitleBody(title, body)
		if err != nil {
			return err
		}
		row := tx.QueryRow(ctx, `
			UPDATE property_knowledge
			SET title = $4, free_text = $5, visibility = $6, updated_at = now()
			WHERE tenant_id = $1 AND property_id = $2 AND id = $3 AND source = 'section'
			RETURNING `+sectionColumns, tenantID, propertyID, sectionID, title, body, visibility)
		u, err := scanSection(row)
		if err != nil {
			return fmt.Errorf("knowledge: update section: %w", err)
		}
		updated = u
		return insertSectionAudit(ctx, tx, tenantID, actorIDPtr(actorUserID), "knowledge.section_updated", sectionID.String(),
			map[string]any{"property_id": propertyID.String()})
	})
	if err != nil {
		return Section{}, err
	}
	return updated, nil
}

func (s *PGService) DeleteSection(ctx context.Context, tenantID, propertyID, sectionID, actorUserID uuid.UUID) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			DELETE FROM property_knowledge
			WHERE tenant_id = $1 AND property_id = $2 AND id = $3 AND source = 'section'`,
			tenantID, propertyID, sectionID)
		if err != nil {
			return fmt.Errorf("knowledge: delete section: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: section %s", ErrNotFound, sectionID)
		}
		return insertSectionAudit(ctx, tx, tenantID, actorIDPtr(actorUserID), "knowledge.section_deleted", sectionID.String(),
			map[string]any{"property_id": propertyID.String()})
	})
}

func (s *PGService) ReorderSections(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, orderedIDs []uuid.UUID) error {
	return store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := requirePropertyExists(ctx, tx, tenantID, propertyID); err != nil {
			return err
		}
		current, err := loadSectionsTx(ctx, tx, tenantID, propertyID)
		if err != nil {
			return err
		}
		if len(orderedIDs) != len(current) {
			return fmt.Errorf("%w: orderedIDs must list every section exactly once", ErrValidation)
		}
		want := make(map[uuid.UUID]bool, len(current))
		for _, sec := range current {
			want[sec.ID] = true
		}
		seen := make(map[uuid.UUID]bool, len(orderedIDs))
		for _, id := range orderedIDs {
			if !want[id] || seen[id] {
				return fmt.Errorf("%w: orderedIDs must list every section exactly once", ErrValidation)
			}
			seen[id] = true
		}
		for i, id := range orderedIDs {
			if _, err := tx.Exec(ctx, `
				UPDATE property_knowledge SET position = $4, updated_at = now()
				WHERE tenant_id = $1 AND property_id = $2 AND id = $3 AND source = 'section'`,
				tenantID, propertyID, id, i+1); err != nil {
				return fmt.Errorf("knowledge: reorder section: %w", err)
			}
		}
		return insertSectionAudit(ctx, tx, tenantID, actorIDPtr(actorUserID), "knowledge.sections_reordered", propertyID.String(),
			map[string]any{"count": len(orderedIDs)})
	})
}

// SaveImportedSections stores chosen parsed sections as host-visible sections
// appended after the existing ones. Suspect content stays host-only until the
// host explicitly flips visibility with UpdateSection.
func (s *PGService) SaveImportedSections(ctx context.Context, tenantID, propertyID, actorUserID uuid.UUID, chosen []ParsedSection) ([]Section, error) {
	if len(chosen) == 0 {
		return nil, fmt.Errorf("%w: no sections chosen", ErrValidation)
	}
	type cleaned struct{ title, body string }
	clean := make([]cleaned, 0, len(chosen))
	for _, sec := range chosen {
		title, body, err := validateSectionTitleBody(sec.Title, sec.Body)
		if err != nil {
			return nil, err
		}
		clean = append(clean, cleaned{title: title, body: body})
	}
	var created []Section
	err := store.WithTenantTx(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := requirePropertyExists(ctx, tx, tenantID, propertyID); err != nil {
			return err
		}
		var count, maxPos int
		if err := tx.QueryRow(ctx, `
			SELECT count(*), COALESCE(max(position), 0) FROM property_knowledge
			WHERE tenant_id = $1 AND property_id = $2 AND source = 'section'`, tenantID, propertyID).Scan(&count, &maxPos); err != nil {
			return fmt.Errorf("knowledge: count sections: %w", err)
		}
		if count+len(clean) > MaxSectionsPerProperty {
			return fmt.Errorf("%w: property would exceed %d sections", ErrTooManySections, MaxSectionsPerProperty)
		}
		created = make([]Section, 0, len(clean))
		for i, sec := range clean {
			row := tx.QueryRow(ctx, `
				INSERT INTO property_knowledge (tenant_id, property_id, source, title, visibility, position, fields, free_text)
				VALUES ($1, $2, 'section', $3, 'host', $4, '{}'::jsonb, $5)
				RETURNING `+sectionColumns, tenantID, propertyID, sec.title, maxPos+1+i, sec.body)
			c, err := scanSection(row)
			if err != nil {
				return fmt.Errorf("knowledge: import section: %w", err)
			}
			created = append(created, c)
		}
		return insertSectionAudit(ctx, tx, tenantID, actorIDPtr(actorUserID), "knowledge.sections_imported", propertyID.String(),
			map[string]any{"count": len(created), "visibility": VisibilityHost})
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// StubService section methods (no database, used when no PG service is wired).

func (StubService) ListSections(context.Context, uuid.UUID, uuid.UUID) ([]Section, error) {
	return nil, ErrNotImplemented
}
func (StubService) CreateSection(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, CreateSectionInput) (Section, error) {
	return Section{}, ErrNotImplemented
}
func (StubService) UpdateSection(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID, UpdateSectionInput) (Section, error) {
	return Section{}, ErrNotImplemented
}
func (StubService) DeleteSection(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID) error {
	return ErrNotImplemented
}
func (StubService) ReorderSections(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, []uuid.UUID) error {
	return ErrNotImplemented
}
func (StubService) SaveImportedSections(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, []ParsedSection) ([]Section, error) {
	return nil, ErrNotImplemented
}
