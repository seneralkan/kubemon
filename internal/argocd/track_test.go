package argocd

import (
	"fmt"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func obj(name string, labels, ann map[string]string) *metav1.ObjectMeta {
	return &metav1.ObjectMeta{Name: name, Namespace: "prod", Labels: labels, Annotations: ann}
}

func TestParseTrackingID(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want TrackingID
		ok   bool
	}{
		{"shop:apps/Deployment:prod/api", TrackingID{"shop", "apps", "Deployment", "prod", "api"}, true},
		{"shop:/Service:prod/api", TrackingID{"shop", "", "Service", "prod", "api"}, true},
		{"argocd_shop:argoproj.io/Rollout:prod/web", TrackingID{"argocd_shop", "argoproj.io", "Rollout", "prod", "web"}, true},
		{"shop:rbac.authorization.k8s.io/ClusterRole:viewer", TrackingID{"shop", "rbac.authorization.k8s.io", "ClusterRole", "", "viewer"}, true},
		{"", TrackingID{}, false},
		{"shop", TrackingID{}, false},
		{"shop:apps/Deployment", TrackingID{}, false},
		{":apps/Deployment:prod/api", TrackingID{}, false},
		{"shop:Deployment:prod/api", TrackingID{}, false},
		{"shop:apps/Deployment:prod/", TrackingID{}, false},
	} {
		got, ok := ParseTrackingID(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseTrackingID(%q) = %+v, %v; want %+v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestMatch(t *testing.T) {
	const app = "tgo-store-integration-service"
	id := func(app, kind, name string) map[string]string {
		group := "apps"
		if kind == "Rollout" {
			group = "argoproj.io"
		}
		return map[string]string{TrackingIDAnnotation: fmt.Sprintf("%s:%s/%s:prod/%s", app, group, kind, name)}
	}
	for _, tc := range []struct {
		name     string
		m        Matcher
		o        *metav1.ObjectMeta
		kind     string
		wantOK   bool
		wantHow  string
		wantValu string
	}{
		{"default label", Matcher{App: app}, obj("api", map[string]string{DefaultLabelKey: app}, nil), "Deployment", true, "label app.kubernetes.io/instance", app},
		{"custom label key", Matcher{App: app, LabelKey: "argocd.argoproj.io/instance"},
			obj("api", map[string]string{"argocd.argoproj.io/instance": app}, nil), "Deployment", true, "label argocd.argoproj.io/instance", app},
		{"custom key ignores default", Matcher{App: app, LabelKey: "argocd.argoproj.io/instance"},
			obj("api", map[string]string{DefaultLabelKey: app}, nil), "Deployment", false, "", ""},
		{"annotation", Matcher{App: app}, obj("api", nil, id(app, "Deployment", "api")), "Deployment", true, "annotation " + TrackingIDAnnotation, app},
		{"annotation rollout", Matcher{App: app}, obj("web", nil, id(app, "Rollout", "web")), "Rollout", true, "annotation " + TrackingIDAnnotation, app},
		{"namespace-prefixed label", Matcher{App: app}, obj("api", map[string]string{DefaultLabelKey: "argocd_" + app}, nil), "Deployment", true, "label app.kubernetes.io/instance", "argocd_" + app},
		{"namespace-prefixed annotation", Matcher{App: app}, obj("api", nil, id("team-a_"+app, "Deployment", "api")), "Deployment", true, "annotation " + TrackingIDAnnotation, "team-a_" + app},
		{"copied manifest: id names another object", Matcher{App: app}, obj("api-copy", nil, id(app, "Deployment", "api")), "Deployment", false, "", ""},
		{"id kind differs", Matcher{App: app}, obj("api", nil, id(app, "Rollout", "api")), "Deployment", false, "", ""},
		{"malformed id", Matcher{App: app}, obj("api", nil, map[string]string{TrackingIDAnnotation: app}), "Deployment", false, "", ""},
		{"app name is a prefix of another app", Matcher{App: "tgo-store"}, obj("api", map[string]string{DefaultLabelKey: app}, nil), "Deployment", false, "", ""},
		{"other app with our name as suffix but no underscore", Matcher{App: "store"}, obj("api", map[string]string{DefaultLabelKey: "tgo-store"}, nil), "Deployment", false, "", ""},
		{"untracked", Matcher{App: app}, obj("api", nil, nil), "Deployment", false, "", ""},
	} {
		group := "apps"
		if tc.kind == "Rollout" {
			group = "argoproj.io"
		}
		value, how, ok := tc.m.Match(tc.o, group, tc.kind)
		if ok != tc.wantOK || how != tc.wantHow || value != tc.wantValu {
			t.Errorf("%s: Match = %q, %q, %v; want %q, %q, %v", tc.name, value, how, ok, tc.wantValu, tc.wantHow, tc.wantOK)
		}
	}
}

func TestCandidates(t *testing.T) {
	objs := []metav1.Object{
		obj("a", map[string]string{DefaultLabelKey: "tgo-store-integration-service"}, nil),
		obj("b", map[string]string{DefaultLabelKey: "tgo-store-integration-service"}, nil),
		obj("c", nil, map[string]string{TrackingIDAnnotation: "payments:apps/Deployment:prod/c"}),
		obj("d", nil, map[string]string{TrackingIDAnnotation: "payments:apps/Deployment:prod/d"}),
		obj("e", nil, map[string]string{TrackingIDAnnotation: "payments:apps/Deployment:prod/e"}),
		obj("f", map[string]string{DefaultLabelKey: "tgo-store-api"}, nil),
		obj("g", nil, nil),
	}
	got := fmt.Sprint(Candidates(objs, "", "tgo-store", 10))
	if want := "[tgo-store-integration-service (2) tgo-store-api (1) payments (3)]"; got != want {
		t.Errorf("Candidates = %s, want %s", got, want)
	}
	if got := Candidates(objs, "", "x", 1); len(got) != 1 || got[0].App != "payments" {
		t.Errorf("limited Candidates = %v, want [payments (3)]", got)
	}
}
