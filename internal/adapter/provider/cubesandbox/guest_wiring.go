package cubesandbox

func (p *Provider) initGuest() { p.guestOps = newGuestOps(p.http, p.guestRequest, p.outputBytes) }
