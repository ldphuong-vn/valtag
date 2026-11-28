package policy

import (
	"context"
	"errors"
	"log"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ldphuong-vn/valtag/server/internal/rbac"
)

type Service struct {
	repo *Repository
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{repo: NewRepository(pool)}
}

type systemTemplateSeed struct {
	Name           string
	CredentialType string
	Description    string
}

// Descriptions explain what each fallback policy enforces — the numbers come
// from DefaultPolicyForTier(DeriveRiskTier(credentialType)) so the text can
// never drift from the actual defaults.
var defaultSystemTemplateSeeds = []systemTemplateSeed{
	{Name: "Default API Key", CredentialType: "api_key", Description: "Fallback for api_key secrets not bound to a custom policy (low tier): leases up to 8h, auto-approved, no reason required, 50 requests/day."},
	{Name: "Default DB Credential", CredentialType: "db_credential", Description: "Fallback for db_credential secrets (medium tier): leases up to 1h, approval + reason (≥10 chars) required, 20 requests/day, 5m cooldown."},
	{Name: "Default SSH Key", CredentialType: "ssh_key", Description: "Fallback for ssh_key secrets (medium tier): leases up to 1h, approval + reason (≥10 chars) required, 20 requests/day, 5m cooldown."},
	{Name: "Default OAuth Token", CredentialType: "oauth_token", Description: "Fallback for oauth_token secrets (medium tier): leases up to 1h, approval + reason (≥10 chars) required, 20 requests/day, 5m cooldown."},
	{Name: "Default Cloud Credential", CredentialType: "cloud_credential", Description: "Fallback for cloud_credential secrets (high tier): leases up to 15m, approval + detailed reason (≥20 chars) required, single-use, access notifications on, 10 requests/day, 15m cooldown."},
	{Name: "Default Personal Session", CredentialType: "personal_session", Description: "Fallback for personal_session secrets (high tier): leases up to 15m, approval + detailed reason required, single-use, access notifications on, 10 requests/day, 15m cooldown."},
}

func (s *Service) requireProjectAdmin(ctx context.Context, projectID, userID string) error {
	ok, err := s.repo.IsProjectAdmin(ctx, projectID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrPolicyForbidden
	}
	return nil
}

func (s *Service) requireSecretPolicyAdmin(ctx context.Context, secret *SecretContext, userID string) error {
	if secret.ProjectID == nil {
		if secret.OwnerUserID != userID {
			return ErrPolicyForbidden
		}
		return nil
	}

	ok, err := s.repo.IsProjectAdmin(ctx, *secret.ProjectID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrPolicyForbidden
	}

	return nil
}

func (s *Service) SeedSystemTemplates(ctx context.Context, projectID string) error {
	for _, item := range defaultSystemTemplateSeeds {
		params := DefaultParametersForCredentialType(item.CredentialType)
		if err := s.repo.EnsureSystemTemplate(ctx, projectID, item.Name, item.Description, item.CredentialType, params); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) ListTemplates(ctx context.Context, projectID, userID string) ([]Template, error) {
	if err := s.requireProjectAdmin(ctx, projectID, userID); err != nil {
		return nil, err
	}
	if err := s.SeedSystemTemplates(ctx, projectID); err != nil {
		return nil, err
	}
	return s.repo.ListTemplates(ctx, projectID)
}

func (s *Service) CreateTemplate(ctx context.Context, projectID, userID, name, description string, baseCredentialType *string, parameters map[string]any) (*Template, error) {
	if err := s.requireProjectAdmin(ctx, projectID, userID); err != nil {
		return nil, err
	}
	params, err := ValidateParameters(parameters)
	if err != nil {
		return nil, ErrPolicyInvalid
	}
	createdBy := userID
	t, err := s.repo.CreateTemplate(ctx, projectID, name, description, baseCredentialType, &createdBy, params, false)
	if err != nil {
		if errors.Is(err, ErrPolicyConflict) {
			return nil, ErrPolicyConflict
		}
		return nil, err
	}
	return t, nil
}

func (s *Service) GetTemplate(ctx context.Context, templateID, userID string) (*Template, error) {
	tpl, err := s.repo.GetTemplate(ctx, templateID)
	if err != nil {
		return nil, err
	}
	if err := s.requireProjectAdmin(ctx, tpl.ProjectID, userID); err != nil {
		return nil, err
	}
	return tpl, nil
}

func (s *Service) UpdateTemplate(ctx context.Context, templateID, userID string, parameters map[string]any, changeNote string) (*TemplateVersion, error) {
	tpl, err := s.repo.GetTemplate(ctx, templateID)
	if err != nil {
		return nil, err
	}
	// System templates ARE editable (2026-11-21, anh): they are the
	// per-project fallback policies — project admins tune them to their risk
	// appetite, versioned like any other change. Deletion stays blocked so a
	// fallback can never disappear by accident.
	if err := s.requireProjectAdmin(ctx, tpl.ProjectID, userID); err != nil {
		return nil, err
	}
	params, err := ValidateParameters(parameters)
	if err != nil {
		return nil, ErrPolicyInvalid
	}
	createdBy := userID
	return s.repo.CreateTemplateVersion(ctx, templateID, params, changeNote, &createdBy)
}

func (s *Service) CloneTemplate(ctx context.Context, templateID, userID, newName string) (*Template, error) {
	source, err := s.repo.GetTemplate(ctx, templateID)
	if err != nil {
		return nil, err
	}
	if err := s.requireProjectAdmin(ctx, source.ProjectID, userID); err != nil {
		return nil, err
	}
	createdBy := userID
	clone, err := s.repo.CreateTemplate(ctx, source.ProjectID, newName, source.Description, source.BaseCredentialType, &createdBy, source.Parameters, false)
	if err != nil {
		if errors.Is(err, ErrPolicyConflict) {
			return nil, ErrPolicyConflict
		}
		return nil, err
	}
	return clone, nil
}

func (s *Service) DeleteTemplate(ctx context.Context, templateID, userID string) error {
	tpl, err := s.repo.GetTemplate(ctx, templateID)
	if err != nil {
		return err
	}
	if tpl.IsSystem {
		return ErrPolicyForbidden
	}
	if err := s.requireProjectAdmin(ctx, tpl.ProjectID, userID); err != nil {
		return err
	}
	return s.repo.DeleteTemplate(ctx, templateID)
}

func (s *Service) ListTemplateVersions(ctx context.Context, templateID, userID string) ([]TemplateVersion, error) {
	tpl, err := s.repo.GetTemplate(ctx, templateID)
	if err != nil {
		return nil, err
	}
	if err := s.requireProjectAdmin(ctx, tpl.ProjectID, userID); err != nil {
		return nil, err
	}
	return s.repo.ListTemplateVersions(ctx, templateID)
}

func (s *Service) GetBinding(ctx context.Context, secretID, userID string) (*SecretPolicyBinding, error) {
	secret, err := s.repo.GetSecretContext(ctx, secretID)
	if err != nil {
		return nil, err
	}
	if secret.ProjectID != nil {
		allowed, err := s.repo.CanProject(ctx, *secret.ProjectID, userID, rbac.ResourceSecret, rbac.ActionRead)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, ErrPolicyForbidden
		}
	} else if secret.OwnerUserID != userID {
		return nil, ErrPolicyForbidden
	}
	return s.repo.GetSecretBinding(ctx, secretID)
}

func (s *Service) UpdateBinding(ctx context.Context, secretID, userID, templateID string, templateVersion int, override map[string]any) (*SecretPolicyBinding, error) {
	secret, err := s.repo.GetSecretContext(ctx, secretID)
	if err != nil {
		return nil, err
	}
	tpl, err := s.repo.GetTemplate(ctx, templateID)
	if err != nil {
		return nil, err
	}
	if secret.ProjectID == nil || tpl.ProjectID != *secret.ProjectID {
		log.Printf("Forbidden because mismatch project")
		return nil, ErrPolicyForbidden
	}
	allowed, err := s.repo.CanProject(ctx, tpl.ProjectID, userID, rbac.ResourceSecret, rbac.ActionWrite)
	if err != nil {
		return nil, err
	}
	if !allowed {
		log.Printf("Forbidden because user cannot write to project")
		return nil, ErrPolicyForbidden
	}
	if _, err := s.repo.GetTemplateVersion(ctx, templateID, templateVersion); err != nil {
		return nil, err
	}
	updatedBy := userID
	binding, err := s.repo.UpsertSecretBinding(ctx, secretID, templateID, templateVersion, override, &updatedBy)
	if err != nil {
		if errors.Is(err, ErrPolicyInvalid) {
			return nil, ErrPolicyInvalid
		}
		return nil, err
	}
	return binding, nil
}

func (s *Service) GrantPolicyReadToAgent(ctx context.Context, secretID, agentID, userID string) (*AgentPolicyPermission, error) {
	secret, err := s.repo.GetSecretContext(ctx, secretID)
	if err != nil {
		return nil, err
	}
	if err := s.requireSecretPolicyAdmin(ctx, secret, userID); err != nil {
		return nil, err
	}

	if secret.ProjectID != nil {
		ok, err := s.repo.AgentInProject(ctx, agentID, *secret.ProjectID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrPolicyForbidden
		}
	}

	return s.repo.GrantAgentPermission(ctx, secretID, agentID, userID)
}

func (s *Service) RevokePolicyReadFromAgent(ctx context.Context, secretID, agentID, userID string) error {
	secret, err := s.repo.GetSecretContext(ctx, secretID)
	if err != nil {
		return err
	}
	if err := s.requireSecretPolicyAdmin(ctx, secret, userID); err != nil {
		return err
	}
	return s.repo.RevokeAgentPermission(ctx, secretID, agentID)
}
