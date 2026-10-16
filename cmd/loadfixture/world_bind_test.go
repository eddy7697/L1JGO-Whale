package main

import (
	"reflect"
	"testing"
)

func TestBindManifestServicesExactIdentity(t *testing.T) {
	original := fixtureNPC{fixturePoint: fixturePoint{4, 100, 100}, Role: "warehouse", NpcID: 60001, Gfx: 10669, SpawnID: 1000007}
	base := serviceSpawnEvidence{Source: "npc", SpawnID: 1000007, NpcID: 60001, ObjectID: 200000001, GfxID: 10669, MapID: 4, PlannedX: 100, PlannedY: 100, X: 101, Y: 100, Active: true}
	makeFixture := func() fixtureManifest {
		return fixtureManifest{NPCs: []fixtureNPC{original}, Actors: []fixtureActor{{fixturePoint: fixturePoint{4, 99, 100}, Index: 0, Role: "warehouse", Warehouse: 0}}}
	}
	tax := func(x, y int32, m int16) int32 {
		if x == 101 {
			return 10
		}
		return 0
	}
	f := makeFixture()
	if err := bindManifestServices(&f, []serviceSpawnEvidence{base}, tax); err != nil {
		t.Fatal(err)
	}
	if f.NPCs[0].ObjectID != base.ObjectID || f.NPCs[0].X != 101 || f.NPCs[0].CastleTaxRate != 10 {
		t.Fatalf("not bound to actual identity %+v", f.NPCs[0])
	}
	for _, tc := range []struct {
		name   string
		mutate func(*serviceSpawnEvidence)
	}{
		{"wrong source", func(r *serviceSpawnEvidence) { r.Source = "mob" }},
		{"wrong spawn", func(r *serviceSpawnEvidence) { r.SpawnID++ }},
		{"wrong template", func(r *serviceSpawnEvidence) { r.NpcID++ }},
		{"wrong gfx", func(r *serviceSpawnEvidence) { r.GfxID++ }},
		{"wrong map", func(r *serviceSpawnEvidence) { r.MapID++ }},
		{"stale manifest", func(r *serviceSpawnEvidence) { r.PlannedX++ }},
		{"inactive", func(r *serviceSpawnEvidence) { r.Active = false }},
		{"missing object", func(r *serviceSpawnEvidence) { r.ObjectID = 0 }},
		{"too far", func(r *serviceSpawnEvidence) { r.X = 104 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := makeFixture()
			r := base
			tc.mutate(&r)
			if err := bindManifestServices(&f, []serviceSpawnEvidence{r}, tax); err == nil {
				t.Fatal("invalid identity accepted")
			}
			if !reflect.DeepEqual(f.NPCs[0], original) {
				t.Fatal("failed binding changed manifest")
			}
		})
	}
	f = makeFixture()
	if err := bindManifestServices(&f, []serviceSpawnEvidence{base, base}, tax); err == nil {
		t.Fatal("duplicate spawn identity accepted")
	}
	f = makeFixture()
	f.Actors[0].X = 90
	if err := bindManifestServices(&f, []serviceSpawnEvidence{base}, tax); err == nil {
		t.Fatal("out-of-range service accepted")
	}
	f = makeFixture()
	f.NPCs[0].SpawnID = 0
	if err := bindManifestServices(&f, []serviceSpawnEvidence{base}, tax); err == nil {
		t.Fatal("required unbound service accepted")
	}
	f = makeFixture()
	n := original
	n.SpawnID++
	f.NPCs = append(f.NPCs, n)
	r := base
	r.SpawnID++
	if err := bindManifestServices(&f, []serviceSpawnEvidence{base, r}, tax); err == nil {
		t.Fatal("duplicate object identity accepted")
	}
}
