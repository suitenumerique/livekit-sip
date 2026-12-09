// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package sip

import (
	"testing"

	"github.com/stretchr/testify/require"

	lkc "github.com/livekit/sip/pkg/sip/pipeline/elements/livekitcompositor"
)

func TestPromptScreens_CodeEntry(t *testing.T) {
	s := newPromptScreens("fr", 10, 3).codeEntry("123")
	require.Equal(t, "Rejoindre une réunion", s.Eyebrow)
	require.Equal(t, "Tapez le code de la réunion, puis #", s.Title)
	require.Equal(t, "123", s.Digits.Entered)
	require.Equal(t, 10, s.Digits.Length)
	require.False(t, s.Digits.Error)
	require.Equal(t, []lkc.ScreenHint{{Key: "*", Label: "Effacer"}}, s.Footer)
}

func TestPromptScreens_RejectedOffersARetryUntilTheLastAttempt(t *testing.T) {
	scr := newPromptScreens("fr", 10, 3)

	retry := scr.codeRejected("1234567809", 2)
	require.Equal(t, lkc.ToneError, retry.Tone)
	require.Equal(t, "Code invalide", retry.Title)
	require.Equal(t, "Essai : 2/3. Vérifiez le code dans l’invitation, puis recommencez.", retry.Body)
	require.True(t, retry.Digits.Error)
	require.Equal(t, []lkc.ScreenHint{{Key: "*", Label: "Recommencer"}}, retry.Footer)

	last := scr.codeRejected("1234567809", 3)
	require.Equal(t, "Essai : 3/3. L’appel va se terminer.", last.Body)
	require.Empty(t, last.Footer)
}

func TestPromptScreens_TimedOutAndConnecting(t *testing.T) {
	scr := newPromptScreens("fr", 10, 3)

	timedOut := scr.timedOut(60)
	require.Equal(t, lkc.IconClock, timedOut.Icon)
	require.Equal(t, "Délai dépassé", timedOut.Title)
	require.Equal(t, "Aucune saisie depuis 60 secondes, l’appel va se terminer.", timedOut.Body)

	connecting := scr.connecting()
	require.True(t, connecting.Spinner)
	require.Equal(t, "Connexion à la réunion", connecting.Caption)
}

func TestPromptScreens_English(t *testing.T) {
	scr := newPromptScreens("en", 10, 3)
	require.Equal(t, "Enter the meeting code, then #", scr.codeEntry("").Title)
	require.Equal(t, "Attempt: 3/3. The call will end.", scr.codeRejected("", 3).Body)
}

func TestPromptScreens_Lobby(t *testing.T) {
	scr := newPromptScreens("fr", 10, 3)
	body := "Vous entrerez dans la réunion dès qu’une personne aura accepté votre demande. Raccrochez pour annuler la demande."

	waiting := scr.waiting()
	require.Equal(t, lkc.ToneWaiting, waiting.Tone)
	require.Equal(t, lkc.IconUserPlus, waiting.Icon)
	require.Equal(t, "En attente d’acceptation", waiting.Title)
	require.Equal(t, body, waiting.Body)
	require.Empty(t, waiting.Eyebrow)
	require.Empty(t, waiting.Footer)

	noAdmin := scr.noAdmin()
	require.Equal(t, lkc.ToneWaiting, noAdmin.Tone)
	require.Equal(t, lkc.IconUserSearch, noAdmin.Icon)
	require.Equal(t, "En attente de l’organisateur", noAdmin.Title)
	require.Equal(t, body, noAdmin.Body)

	accepted := scr.accepted()
	require.Equal(t, lkc.ToneSuccess, accepted.Tone)
	require.Equal(t, lkc.IconUserCheck, accepted.Icon)
	require.Equal(t, "Demande acceptée", accepted.Title)
	require.Equal(t, "Vous allez rejoindre la réunion d’ici quelques secondes.", accepted.Body)

	denied := scr.denied()
	require.Equal(t, lkc.ToneError, denied.Tone)
	require.Equal(t, lkc.IconUserX, denied.Icon)
	require.Equal(t, "Demande refusée", denied.Title)
	require.Equal(t, "Votre demande de participation a été refusée. L’appel va se terminer.", denied.Body)
	require.Empty(t, denied.Footer)

	noAnswer := scr.noAnswer()
	require.Equal(t, lkc.ToneAccent, noAnswer.Tone)
	require.Equal(t, lkc.IconUser, noAnswer.Icon)
	require.Equal(t, "Aucune réponse", noAnswer.Title)
	require.Equal(t, "Vous pouvez renvoyer la demande, ou raccrocher.", noAnswer.Body)
	require.Equal(t, []lkc.ScreenHint{{Key: "1", Label: "Renvoyer la demande"}}, noAnswer.Footer)
}

func TestPromptScreens_LobbyEnglish(t *testing.T) {
	scr := newPromptScreens("en", 10, 3)
	require.Equal(t, "Waiting for approval", scr.waiting().Title)
	require.Equal(t, "Waiting for the organiser", scr.noAdmin().Title)
	require.Equal(t, "Request accepted", scr.accepted().Title)
	require.Equal(t, "Request declined", scr.denied().Title)
	require.Equal(t, "No answer", scr.noAnswer().Title)
	require.Equal(t, "Send the request again", scr.noAnswer().Footer[0].Label)
}
