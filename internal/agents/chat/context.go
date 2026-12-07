package chat

import "denova/internal/book"

// readReferencedFile reads one explicit workspace reference without applying a
// second, caller-local budget. The shared context assembler is the sole owner
// of UTF-8-safe truncation and model-visible truncation notices.
func readReferencedFile(bookService *book.Service, relPath string) (string, error) {
	return bookService.ReadFile(relPath)
}
