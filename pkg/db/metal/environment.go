package metal

// Environment describes this metal-stack deployment
// Only one instance of a environment will be present and get created on the first get request.
type Environment struct {
	Base
	ContactDetails string `rethinkdb:"contact_details" json:"contact_details"`
	AfterLoginURL  string `rethinkdb:"after_login_url" json:"after_login_url"`
}
