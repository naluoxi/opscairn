package dockermanagement

import (
	"strings"
	"testing"
)

func TestRequestBoundary(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, request := range []Request{
		{Operation: "status"}, {Operation: "list"}, {Operation: "inspect", ID: id},
		{Operation: "start", ID: id}, {Operation: "stop", ID: id}, {Operation: "restart", ID: id},
		{Operation: "logs", ID: id, Tail: 1}, {Operation: "logs", ID: id, Tail: 1000, Follow: true},
	} {
		if !request.Valid() {
			t.Fatalf("valid request rejected: %+v", request)
		}
	}
	for _, request := range []Request{
		{Operation: "delete", ID: id}, {Operation: "http://engine/containers/json"},
		{Operation: "status", ID: id}, {Operation: "list", Follow: true},
		{Operation: "start", ID: "short"}, {Operation: "start", ID: strings.ToUpper(id)},
		{Operation: "inspect", ID: id, Tail: 1}, {Operation: "logs", ID: id},
		{Operation: "logs", ID: id, Tail: 1001}, {Operation: "logs", ID: id, Tail: -1},
	} {
		if request.Valid() {
			t.Fatalf("invalid request accepted: %+v", request)
		}
	}
}
