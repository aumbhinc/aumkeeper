package services

import "time"

// notifyTimeout bounds an email to AumKeeper's own team that is sent while
// a customer waits. The record is already saved, and the server closes a
// response after 10s, so a slow mail server must not hold it that long.
const notifyTimeout = 5 * time.Second
