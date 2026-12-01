//go:build integration

package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// §3.18: the declension shape is enforced by the DATABASE, not only by Go.
// A row may carry a singular, a plural or both, and every declension it does
// carry is exactly 6 non-empty case forms — anything else is rejected by a
// CHECK constraint on glossary_entries and on the staged patches in
// glossary_entry_updates_pending.

func insertEntryRaw(ctx context.Context, db *storage.DB, glossaryID uuid.UUID, sg, pl []string) error {
	// Raw INSERT on purpose: the point is what the DB refuses, so the repo's
	// own params struct must not stand between the test and the constraint.
	q := storage.QB.
		Insert("glossary_entries").
		Columns("glossary_id", "term_original", "term_translated", "forms_sg", "forms_pl").
		Values(glossaryID, "林峰-"+uuid.NewString(), "Линь Фэн", sg, pl)

	sql, args, err := q.ToSql()
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, sql, args...)
	return err
}

func TestGlossaryEntryFormsCheckConstraints(t *testing.T) {
	db := testdb.New(t)
	repo := storage.NewGlossaryRepo(db)
	ctx := context.Background()
	g := newGlossary(t, repo, true)

	six := []string(testDecl("Линь Фэн"))
	sixPl := []string(testDecl("Линь Фэны"))

	// Accepted shapes: sg only, pl only, both.
	for _, ok := range []struct {
		name   string
		sg, pl []string
	}{
		{"singular only", six, nil},
		{"plural only", nil, sixPl},
		{"both", six, sixPl},
	} {
		t.Run("accepts "+ok.name, func(t *testing.T) {
			if err := insertEntryRaw(ctx, db, g.ID, ok.sg, ok.pl); err != nil {
				t.Fatalf("insert %s rejected: %v", ok.name, err)
			}
		})
	}

	// Rejected shapes.
	for _, bad := range []struct {
		name   string
		sg, pl []string
	}{
		{"five forms", six[:5], nil},
		{"seven forms", append(append([]string{}, six...), "лишняя"), nil},
		{"empty element", []string{"Линь Фэн", "", "Линь Фэну", "Линь Фэна", "Линь Фэном", "Линь Фэне"}, nil},
		{"plural with five forms", six, sixPl[:5]},
		{"both NULL", nil, nil},
	} {
		t.Run("rejects "+bad.name, func(t *testing.T) {
			err := insertEntryRaw(ctx, db, g.ID, bad.sg, bad.pl)
			if err == nil {
				t.Fatalf("the database accepted %s", bad.name)
			}
			if !strings.Contains(err.Error(), "glossary_entries_forms") {
				t.Errorf("error = %v, want a forms CHECK violation", err)
			}
		})
	}

	// A NULL element is refused too (array_position on NULL, not just on "").
	t.Run("rejects null element", func(t *testing.T) {
		const sql = `INSERT INTO glossary_entries (glossary_id, term_original, term_translated, forms_sg)
			VALUES ($1, $2, 'Линь Фэн', ARRAY['Линь Фэн', NULL, 'Линь Фэну', 'Линь Фэна', 'Линь Фэном', 'Линь Фэне'])`
		if _, err := db.Exec(ctx, sql, g.ID, "林峰-"+uuid.NewString()); err == nil {
			t.Fatal("the database accepted a NULL case form")
		}
	})
}

func TestPendingUpdatePatchFormsCheckConstraint(t *testing.T) {
	db := testdb.New(t)
	repo := storage.NewGlossaryRepo(db)
	ctx := context.Background()
	g := newGlossary(t, repo, true)
	entry := newEntry(t, repo, g.ID, true)
	jobID := uuid.New()

	insertPatch := func(patch string) error {
		q := storage.QB.
			Insert("glossary_entry_updates_pending").
			Columns("job_id", "entry_id", "patch").
			Values(jobID, entry.ID, patch).
			Suffix("ON CONFLICT (job_id, entry_id) DO UPDATE SET patch = EXCLUDED.patch")

		sql, args, err := q.ToSql()
		if err != nil {
			return err
		}
		_, err = db.Exec(ctx, sql, args...)
		return err
	}

	six := `["Линь Фэн","Линь Фэна","Линь Фэну","Линь Фэна","Линь Фэном","Линь Фэне"]`
	if err := insertPatch(`{"term_translated":"Линь Фэн","forms_sg":` + six + `}`); err != nil {
		t.Fatalf("valid patch rejected: %v", err)
	}

	for name, patch := range map[string]string{
		"five forms":    `{"term_translated":"Линь Фэн","forms_sg":["a","b","c","d","e"]}`,
		"seven forms":   `{"term_translated":"Линь Фэн","forms_sg":["a","b","c","d","e","f","g"]}`,
		"empty element": `{"term_translated":"Линь Фэн","forms_sg":["a","","c","d","e","f"]}`,
		"null element":  `{"term_translated":"Линь Фэн","forms_sg":["a",null,"c","d","e","f"]}`,
		"no declension": `{"term_translated":"Линь Фэн"}`,
		"bad plural":    `{"term_translated":"Линь Фэн","forms_sg":` + six + `,"forms_pl":["a","b"]}`,
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			if err := insertPatch(patch); err == nil {
				t.Fatalf("the database accepted a patch with %s", name)
			}
		})
	}
}

// A draft with both declensions survives the promote unchanged, and a
// plural-only entry round-trips through pgx (TEXT[] → domain.Declension).
func TestDraftPromoteCarriesBothDeclensions(t *testing.T) {
	db := testdb.New(t)
	repo := storage.NewGlossaryRepo(db)
	ctx := context.Background()
	g := newGlossary(t, repo, true)
	jobID := uuid.New()
	scope := domain.JobGlossaryScope(jobID)
	cat := domain.CategoryCreature

	sg := testDecl("Огненный Лев")
	pl := testDecl("Огненные Львы")
	draft, err := repo.CreateEntry(ctx, &domain.CreateGlossaryEntryParams{
		GlossaryID: g.ID, TermOriginal: "火焰狮", TermTranslated: "Огненный Лев", Category: &cat,
		Singular: sg, Plural: pl, AutoGenerated: true, DraftJobID: &jobID,
	})
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if draft.Number() != domain.NumberSgPl {
		t.Fatalf("draft number = %q, want sg_pl", draft.Number())
	}

	// A plural-only draft is legal too.
	plOnly := testDecl("Небесные Врата")
	if _, err := repo.CreateEntry(ctx, &domain.CreateGlossaryEntryParams{
		GlossaryID: g.ID, TermOriginal: "天门", TermTranslated: "Небесные Врата",
		Plural: plOnly, AutoGenerated: true, DraftJobID: &jobID,
	}); err != nil {
		t.Fatalf("create plural-only draft: %v", err)
	}

	if err := storage.Tx(ctx, db, func(ctx context.Context) error {
		_, err := repo.PromoteDrafts(ctx, jobID)
		return err
	}); err != nil {
		t.Fatalf("promote: %v", err)
	}

	got, err := repo.GetEntryByID(ctx, draft.ID)
	if err != nil || got == nil {
		t.Fatalf("reload promoted entry: %v", err)
	}
	if got.Number() != domain.NumberSgPl {
		t.Fatalf("promoted number = %q, want sg_pl", got.Number())
	}
	for i := range sg {
		if got.Singular[i] != sg[i] || got.Plural[i] != pl[i] {
			t.Fatalf("declensions changed on promote: %v / %v", got.Singular, got.Plural)
		}
	}
	if err := got.ValidateForms(); err != nil {
		t.Errorf("promoted entry violates the invariant: %v", err)
	}

	found, err := repo.FindByOriginalTerm(ctx, g.ID, "天门")
	if err != nil || found == nil {
		t.Fatalf("plural-only entry not committed: %v", err)
	}
	if found.Number() != domain.NumberPl || len(found.Singular) != 0 {
		t.Errorf("plural-only entry = %+v, want number=pl with no singular", found)
	}
	if found.Plural[domain.CasePre] != plOnly[domain.CasePre] {
		t.Errorf("plural declension = %v, want %v", found.Plural, plOnly)
	}

	// The scope reads see the same thing (§3.15 unchanged).
	inScope, err := repo.GetEntryByIDInScope(ctx, draft.ID, scope)
	if err != nil || inScope == nil || inScope.Number() != domain.NumberSgPl {
		t.Errorf("in-scope read = %+v, %v", inScope, err)
	}
}

// A staged update replaces the whole declension set and applies it at commit.
func TestStagedUpdateCarriesDeclensions(t *testing.T) {
	db := testdb.New(t)
	repo := storage.NewGlossaryRepo(db)
	ctx := context.Background()
	g := newGlossary(t, repo, true)
	jobID := uuid.New()
	scope := domain.JobGlossaryScope(jobID)

	entry := committedEntry(t, repo, g.ID, "火焰狮", "Огненный лев")
	upd := *entry
	upd.TermTranslated = "Огненный Лев"
	upd.Singular = testDecl("Огненный Лев")
	upd.Plural = testDecl("Огненные Львы")
	if err := repo.UpdateEntryInScope(ctx, &upd, scope); err != nil {
		t.Fatalf("staged update: %v", err)
	}

	staged, _ := repo.GetEntryByIDInScope(ctx, entry.ID, scope)
	if staged.Number() != domain.NumberSgPl {
		t.Fatalf("the run reads number %q, want sg_pl", staged.Number())
	}
	committed, _ := repo.GetEntryByID(ctx, entry.ID)
	if committed.Number() != domain.NumberSg {
		t.Errorf("committed row already carries the staged plural: %+v", committed.Plural)
	}

	if err := storage.Tx(ctx, db, func(ctx context.Context) error {
		_, err := repo.PromoteDrafts(ctx, jobID)
		return err
	}); err != nil {
		t.Fatalf("promote: %v", err)
	}
	after, _ := repo.GetEntryByID(ctx, entry.ID)
	if after.Number() != domain.NumberSgPl || after.Plural[domain.CaseNom] != "Огненные Львы" {
		t.Errorf("committed row after promote = %+v", after)
	}
}
