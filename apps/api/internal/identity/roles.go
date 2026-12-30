// Package identity owns login accounts: who a person is, which customer they
// belong to, and what their role allows. It knows nothing about HTTP.
package identity

import "slices"

type Role string

const (
	PlatformAdmin  Role = "platform_admin"
	Finance        Role = "finance"
	CustomerAdmin  Role = "customer_admin"
	CustomerMember Role = "customer_member"
)

type Permission string

const (
	// PlatformManage covers every setting that is not listed below: upstream
	// providers, routing, vault, audit and so on. Customers never get it.
	PlatformManage    Permission = "platform.manage"
	OrganizationsRead Permission = "organizations.read" // the list of all customers
	KeysRead          Permission = "keys.read"
	KeysManage        Permission = "keys.manage"
	ProjectsManage    Permission = "projects.manage"
	UsageRead         Permission = "usage.read"
	BillingRead       Permission = "billing.read"
	BillingWrite      Permission = "billing.write"
	UsersManage       Permission = "users.manage"
	AgentsManage      Permission = "agents.manage"  // connect and disconnect AI tools
	AgentsApprove     Permission = "agents.approve" // decide on what an AI asks for; the change itself needs its own permission too
)

var permissions = map[Role][]Permission{
	PlatformAdmin:  {PlatformManage, OrganizationsRead, KeysRead, KeysManage, ProjectsManage, UsageRead, BillingRead, BillingWrite, UsersManage, AgentsManage, AgentsApprove},
	Finance:        {OrganizationsRead, UsageRead, BillingRead, BillingWrite, AgentsApprove},
	CustomerAdmin:  {KeysRead, KeysManage, ProjectsManage, UsageRead, BillingRead, UsersManage, AgentsManage, AgentsApprove},
	CustomerMember: {KeysRead, UsageRead},
}

func (r Role) Valid() bool               { return permissions[r] != nil }
func (r Role) Permissions() []Permission { return slices.Clone(permissions[r]) }

// IsCustomer reports whether accounts with this role belong to an organization.
func (r Role) IsCustomer() bool { return r == CustomerAdmin || r == CustomerMember }

// NeedsMFA covers every role that can change accounts or move money.
func (r Role) NeedsMFA() bool { return r != CustomerMember }

// Principal is the caller of one API request.
type Principal struct {
	UserID           string `json:"id"`
	Email            string `json:"email"`
	DisplayName      string `json:"displayName"`
	Role             Role   `json:"role"`
	OrganizationID   string `json:"organizationId,omitempty"`
	OrganizationName string `json:"organizationName,omitempty"`
}

func (p Principal) Can(permission Permission) bool {
	// A customer account without an organization must not fall through to "all".
	if p.Role.IsCustomer() != (p.OrganizationID != "") {
		return false
	}
	return slices.Contains(permissions[p.Role], permission)
}

// mayManage reports whether p may create or change an account with this role
// in this organization. Customers manage only their own colleagues.
func (p Principal) mayManage(role Role, organizationID string) bool {
	if !p.Can(UsersManage) || !role.Valid() {
		return false
	}
	return !p.Role.IsCustomer() || (role.IsCustomer() && organizationID == p.OrganizationID)
}
