package mfa

import "testing"

func TestResealMovesASecretToTheCurrentKey(t *testing.T) {
	older, err := NewVault("older-key")
	if err != nil {
		t.Fatal(err)
	}
	rotating, err := NewVault("newer-key", "older-key")
	if err != nil {
		t.Fatal(err)
	}
	newer, err := NewVault("newer-key", "")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := older.Seal("totp-secret", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := rotating.Open(sealed, "u1"); err != nil || plain != "totp-secret" {
		t.Fatalf("rotating vault must open the old seal: %q %v", plain, err)
	}
	if _, err := newer.Open(sealed, "u1"); err == nil {
		t.Fatal("the new key alone must not open the old seal")
	}
	resealed, changed, err := rotating.Reseal(sealed, "u1")
	if err != nil || !changed {
		t.Fatalf("reseal: changed %v err %v", changed, err)
	}
	if plain, err := newer.Open(resealed, "u1"); err != nil || plain != "totp-secret" {
		t.Fatalf("resealed secret must open with the new key: %q %v", plain, err)
	}
	if again, changed, err := rotating.Reseal(resealed, "u1"); err != nil || changed || again != resealed {
		t.Fatalf("a current seal must stay untouched: changed %v err %v", changed, err)
	}
	if _, _, err := newer.Reseal(sealed, "u1"); err == nil {
		t.Fatal("an unreadable seal must be reported")
	}
}
