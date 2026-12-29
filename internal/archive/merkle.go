package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// The records of a file are the leaves of a hash tree like the one in RFC
// 6962. A single record can so be proven to belong to a stamped file without
// disclosing the records of anybody else.

type hash = [sha256.Size]byte

func leafHash(line []byte) hash {
	h := sha256.New()
	h.Write([]byte{0})
	h.Write(line)
	return hash(h.Sum(nil))
}

func nodeHash(l, r hash) hash {
	b := make([]byte, 1, 1+2*sha256.Size)
	b[0] = 1
	return sha256.Sum256(append(append(b, l[:]...), r[:]...))
}

// proof is the path from a record to the root. Each step is a neighbour hash
// in hex, prefixed with the side it is on: "L" or "R".
type proof struct {
	File  string   `json:"file"`
	Index int64    `json:"index"` // position in the file, from 0
	Path  []string `json:"path"`
}

type subtree struct {
	hash   hash
	leaves int64
	proofs []*proof
}

// tree needs memory only for its height and for the proofs asked for.
type tree struct {
	stack []subtree
	n     int64
}

// add appends a record. p is nil when no proof is needed.
func (t *tree) add(line []byte, p *proof) {
	s := subtree{hash: leafHash(line), leaves: 1}
	if p != nil {
		p.Index = t.n
		s.proofs = []*proof{p}
	}
	t.n++
	for len(t.stack) > 0 && t.stack[len(t.stack)-1].leaves == s.leaves {
		s = join(t.stack[len(t.stack)-1], s)
		t.stack = t.stack[:len(t.stack)-1]
	}
	t.stack = append(t.stack, s)
}

func join(l, r subtree) subtree {
	for _, p := range l.proofs {
		p.Path = append(p.Path, "R"+hex.EncodeToString(r.hash[:]))
	}
	for _, p := range r.proofs {
		p.Path = append(p.Path, "L"+hex.EncodeToString(l.hash[:]))
	}
	return subtree{nodeHash(l.hash, r.hash), l.leaves + r.leaves, append(l.proofs, r.proofs...)}
}

// root finishes the tree and all proofs.
func (t *tree) root() string {
	if len(t.stack) == 0 {
		h := sha256.Sum256(nil)
		return hex.EncodeToString(h[:])
	}
	s := t.stack[len(t.stack)-1]
	for i := len(t.stack) - 2; i >= 0; i-- {
		s = join(t.stack[i], s)
	}
	t.stack = []subtree{s}
	return hex.EncodeToString(s.hash[:])
}

// check computes the root that follows from line and its path.
func (p *proof) check(line []byte) (string, error) {
	h := leafHash(line)
	for _, s := range p.Path {
		b, err := hex.DecodeString(s[min(1, len(s)):])
		if err != nil || len(b) != sha256.Size {
			return "", errors.New("malformed proof")
		}
		switch s[0] {
		case 'L':
			h = nodeHash(hash(b), h)
		case 'R':
			h = nodeHash(h, hash(b))
		default:
			return "", errors.New("malformed proof")
		}
	}
	return hex.EncodeToString(h[:]), nil
}
