package project

import "testing"

func TestStoreDirNameBaseProducesPortableReadableNames(t *testing.T) {
	tests := map[string]string{
		" My Project ": "My-Project",
		"我的/小说":        "我的-小说",
		"✨":            "Project",
		"CON":          "Project-CON",
		"COM¹":         "Project-COM¹",
		"Cafe\u0301":   "Café",
	}
	for input, want := range tests {
		if got := storeDirNameBase(input); got != want {
			t.Errorf("storeDirNameBase(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestStoreDirNameValidationUsesCaseInsensitiveCollisionKeys(t *testing.T) {
	projects := []Record{
		{ID: "project-one", Type: TypeGeneral, StoreDirName: "Book"},
		{ID: "project-two", Type: TypeGeneral, StoreDirName: "book"},
	}
	if err := validateStoreDirNames(projects); err == nil {
		t.Fatal("case-insensitive Store directory collision was accepted")
	}
}
