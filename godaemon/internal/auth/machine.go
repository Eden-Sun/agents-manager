package auth

import "net/http"

func CarriesMachineCredentials(h http.Header) bool {
	return present(h, headerBotID) || present(h, headerBotToken) ||
		present(h, headerServiceID) || present(h, headerServiceTok) || CarriesChildCredentials(h)
}
