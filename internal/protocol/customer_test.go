package protocol

import (
	"reflect"
	"strings"
	"testing"
)

func customerFixture(t *testing.T) CustomerV1 {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, err := EntityDValue(EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := CustomerCoordinate(owner, repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	intakeD, err := EntityDValue(EntityIntake, repository, strings.Repeat("d", 64))
	if err != nil {
		t.Fatal(err)
	}
	return CustomerV1{
		Schema: SchemaCustomerV1, ID: "acme", CustomerCoordinate: coordinate,
		Repository: repository, Policy: "30910:" + owner + ":" + policyD,
		PolicyEventID: strings.Repeat("b", 64), Action: CustomerActionCreate, Name: "Acme Corp", Tier: "strategic",
		ExternalRefs: []CustomerExternalReferenceV1{{Label: "crm", Value: "acct-42"}},
		Contacts:     []CustomerContactV1{{PubKey: strings.Repeat("c", 64), Label: "Primary"}},
		RequestLinks: []CustomerRequestLinkV1{
			{Kind: CustomerRequestIntake, Ref: "30910:" + owner + ":" + intakeD},
			{Kind: CustomerRequestTask, Ref: "task-42"},
		},
	}
}

func TestCustomerAcceptedVectors(t *testing.T) {
	root := customerFixture(t)
	entity, err := BuildCustomerEntity(root)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeCustomer(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, root) {
		t.Fatalf("round trip changed payload: %#v", decoded)
	}

	next := root
	next.PreviousEventID = strings.Repeat("d", 64)
	next.Action = CustomerActionLinkRequest
	next.RequestLinks = append([]CustomerRequestLinkV1(nil), root.RequestLinks...)
	next.RequestLinks = append(next.RequestLinks, CustomerRequestLinkV1{Kind: CustomerRequestTask, Ref: "task-43"})
	if err := ValidateCustomer(next); err != nil {
		t.Fatalf("successor vector: %v", err)
	}
	if err := ValidateCustomerRevisionSuccession(root, next); err != nil {
		t.Fatalf("succession vector: %v", err)
	}
}

func TestCustomerRefusedVectors(t *testing.T) {
	root := customerFixture(t)
	vectors := map[string]func(*CustomerV1){
		"unknown schema":    func(c *CustomerV1) { c.Schema = "manifest.customer.v2" },
		"unbounded name":    func(c *CustomerV1) { c.Name = strings.Repeat("x", MaxCustomerNameBytes+1) },
		"noncanonical tier": func(c *CustomerV1) { c.Tier = "Enterprise Tier" },
		"credential URL": func(c *CustomerV1) {
			c.ExternalRefs = []CustomerExternalReferenceV1{{Label: "portal", Value: "https://user:secret@example.com/customer"}}
		},
		"bad contact pubkey": func(c *CustomerV1) { c.Contacts = []CustomerContactV1{{PubKey: "nope"}} },
		"empty contact":      func(c *CustomerV1) { c.Contacts = []CustomerContactV1{{}} },
		"bad link kind":      func(c *CustomerV1) { c.RequestLinks = []CustomerRequestLinkV1{{Kind: "issue", Ref: "task-1"}} },
		"cross repository intake": func(c *CustomerV1) {
			other := "30617:" + strings.Repeat("a", 64) + ":other"
			d, _ := EntityDValue(EntityIntake, other, strings.Repeat("e", 64))
			c.RequestLinks = []CustomerRequestLinkV1{{Kind: CustomerRequestIntake, Ref: "30910:" + strings.Repeat("a", 64) + ":" + d}}
		},
		"duplicate link": func(c *CustomerV1) {
			c.RequestLinks = []CustomerRequestLinkV1{{Kind: CustomerRequestTask, Ref: "task-1"}, {Kind: CustomerRequestTask, Ref: "task-1"}}
		},
		"unsorted links": func(c *CustomerV1) {
			c.RequestLinks = []CustomerRequestLinkV1{{Kind: CustomerRequestTask, Ref: "z"}, {Kind: CustomerRequestTask, Ref: "a"}}
		},
	}
	for name, mutate := range vectors {
		t.Run(name, func(t *testing.T) {
			candidate := root
			mutate(&candidate)
			if err := ValidateCustomer(candidate); err == nil {
				t.Fatal("refused vector was accepted")
			}
		})
	}

	archived := root
	at := int64(1)
	archived.ArchivedAt = &at
	archived.Action = CustomerActionArchive
	archived.PreviousEventID = strings.Repeat("c", 64)
	next := archived
	next.Action = CustomerActionUpdate
	next.PreviousEventID = strings.Repeat("d", 64)
	if err := ValidateCustomerRevisionSuccession(archived, next); err == nil {
		t.Fatal("archive was not terminal")
	}
}
