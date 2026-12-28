package magiclink

// Created is dispatched after Create stored a link. The link holds its token, so do
// not log the event.
type Created struct{ Link Link }

// Visited is dispatched after Visit counted a visit.
type Visited struct{ ID string }

// Deleted is dispatched for each link that DeleteExpired deletes.
type Deleted struct{ Link Link }
