package platform

import (
	"context"
	"testing"
)

func TestFoundationResourceLifecycle(t *testing.T) {
	repository := NewMemoryRepository()
	service := NewFoundationService(repository)
	workspace, err := service.CreateWorkspace(context.Background(), CreateWorkspaceInput{Name: "AI Platform", Environment: "production"})
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}
	project, err := service.CreateProject(context.Background(), CreateProjectInput{WorkspaceID: workspace.ID, Name: "Support Copilot", BudgetUSD: 5000})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if project.WorkspaceID != workspace.ID {
		t.Fatalf("unexpected resources: workspace=%+v project=%+v", workspace, project)
	}
	workspaces, _ := service.ListWorkspaces(context.Background(), "org_topoai")
	projects, _ := service.ListProjects(context.Background(), "org_topoai", workspace.ID)
	if len(workspaces) == 0 || len(projects) != 1 {
		t.Fatalf("unexpected list counts: workspaces=%d projects=%d", len(workspaces), len(projects))
	}
}

func TestFoundationRejectsInvalidModel(t *testing.T) {
	service := NewFoundationService(NewMemoryRepository())
	if _, err := service.UpsertModel(context.Background(), UpsertModelInput{ID: "model", Provider: "provider", DisplayName: "Model"}); err == nil {
		t.Fatal("expected invalid model limits error")
	}
}
