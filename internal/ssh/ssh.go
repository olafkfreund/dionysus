package ssh

import (
	"fmt"
	"log"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
	"github.com/charmbracelet/wish"
	wishbm "github.com/charmbracelet/wish/bubbletea"
	"github.com/charmbracelet/wish/logging"
	"github.com/cloud-slides/internal/db"
)

// Server wraps the wish SSH server
type Server struct {
	server *ssh.Server
	db     *db.Client
}

// NewServer creates a new SSH server instance
func NewServer(addr string, hostKeyPath string, client *db.Client) (*Server, error) {
	s := &Server{db: client}

	ws, err := wish.NewServer(
		wish.WithAddress(addr),
		wish.WithHostKeyPath(hostKeyPath),
		wish.WithMiddleware(
			wishbm.Middleware(s.teaHandler),
			logging.Middleware(),
		),
	)
	if err != nil {
		return nil, err
	}

	s.server = ws
	return s, nil
}

// Start starts the SSH server in a background routine or blocks
func (s *Server) Start() error {
	log.Printf("Starting SSH server on %s", s.server.Addr)
	return s.server.ListenAndServe()
}

// Close stops the SSH server
func (s *Server) Close() error {
	return s.server.Close()
}

// Main Bubble Tea App handler for SSH sessions
func (s *Server) teaHandler(sess ssh.Session) (tea.Model, []tea.ProgramOption) {
	pty, _, active := sess.Pty()
	if !active {
		wish.Fatalln(sess, "no active terminal")
		return nil, nil
	}

	args := sess.Command()
	width := pty.Window.Width
	height := pty.Window.Height

	// Check if the user passed commands like: present <id>
	if len(args) >= 2 && args[0] == "present" {
		presID := args[1]
		pres, err := s.db.GetPresentation(presID)
		if err != nil || pres == nil {
			wish.Fatalln(sess, fmt.Sprintf("presentation not found: %s", presID))
			return nil, nil
		}
		return newSlideViewer(pres.Title, pres.Content, width, height, false, nil, pty.Term), []tea.ProgramOption{tea.WithAltScreen()}
	}

	// Default to showing the presentation dashboard list
	// For demo/simplicity, we list all presentations in the DB.
	// In a real environment, we'd associate this with the SSH user or a public listing.
	presList, err := s.db.GetAllPresentations()
	if err != nil {
		wish.Fatalln(sess, "failed to query presentations")
		return nil, nil
	}

	return newDashboard(presList, width, height, s.db, pty.Term), []tea.ProgramOption{tea.WithAltScreen()}
}


// --- Bubble Tea Dashboard Model ---

type dashboardModel struct {
	presentations []db.Presentation
	cursor        int
	width         int
	height        int
	selectedModel tea.Model
	activeView    string // "list" or "slides"
	dbClient      *db.Client
	term          string
}

func newDashboard(list []db.Presentation, w, h int, dbClient *db.Client, term string) *dashboardModel {
	return &dashboardModel{
		presentations: list,
		cursor:        0,
		width:         w,
		height:        h,
		activeView:    "list",
		dbClient:      dbClient,
		term:          term,
	}
}

func (m *dashboardModel) Init() tea.Cmd {
	return nil
}

func (m *dashboardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		if m.activeView == "slides" {
			newModel, cmd := m.selectedModel.Update(msg)
			m.selectedModel = newModel
			return m, cmd
		}
		return m, nil

	case tea.KeyMsg:
		if m.activeView == "slides" {
			if msg.String() == "q" || msg.String() == "esc" {
				m.activeView = "list"
				// Refresh the presentation list in case anything changed
				if list, err := m.dbClient.GetAllPresentations(); err == nil {
					m.presentations = list
				}
				return m, nil
			}
			newModel, cmd := m.selectedModel.Update(msg)
			m.selectedModel = newModel
			return m, cmd
		}

		switch msg.String() {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.presentations)-1 {
				m.cursor++
			}
		case "enter":
			if len(m.presentations) > 0 {
				p := m.presentations[m.cursor]
				m.selectedModel = newSlideViewer(p.Title, p.Content, m.width, m.height, true, m, m.term)
				m.activeView = "slides"
			}
		}
	}
	return m, nil
}

func (m *dashboardModel) View() string {
	if m.activeView == "slides" {
		return m.selectedModel.View()
	}

	var s strings.Builder
	s.WriteString(lipgloss.NewStyle().
		Foreground(lipgloss.Color("#fe8019")).
		Bold(true).
		Render("DIONYSUS TERMINAL PRESENTER\n\n"))

	s.WriteString("Select a presentation to present, or press 'q' to exit:\n\n")

	for i, p := range m.presentations {
		cursorStr := "  "
		style := lipgloss.NewStyle()
		if m.cursor == i {
			cursorStr = "> "
			style = style.Foreground(lipgloss.Color("#00ffd2")).Bold(true)
		}
		sourceType := fmt.Sprintf("[%s]", strings.ToUpper(p.SourceType))
		s.WriteString(fmt.Sprintf("%s%s %-12s - %s\n", cursorStr, style.Render(p.Title), lipgloss.NewStyle().Foreground(lipgloss.Color("#555555")).Render(sourceType), p.UpdatedAt.Format("2006-01-02 15:04")))
	}

	if len(m.presentations) == 0 {
		s.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#888888")).Render("  No presentations available. Use the web dashboard to sync or import slides.\n"))
	}

	s.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color("#444444")).Render("[up/down: navigate | enter: present | q: quit]"))
	return s.String()
}

// --- Bubble Tea Slide Viewer Model ---

type slideViewerModel struct {
	title      string
	slides     []string
	current    int
	width      int
	height     int
	backToList bool
	parent     *dashboardModel
	proto      Protocol
}

func newSlideViewer(title, content string, w, h int, backToList bool, parent *dashboardModel, term string) *slideViewerModel {
	// Split slides by horizontal rule
	rawSlides := strings.Split(content, "\n---")
	var slides []string
	for _, s := range rawSlides {
		slides = append(slides, strings.TrimSpace(s))
	}

	return &slideViewerModel{
		title:      title,
		slides:     slides,
		current:    0,
		width:      w,
		height:     h,
		backToList: backToList,
		parent:     parent,
		proto:      DetectProtocol(term),
	}
}

func (m *slideViewerModel) Init() tea.Cmd {
	return nil
}

func (m *slideViewerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil
	case tea.KeyMsg:
		switch msg.String() {
		case "right", "space", "l", "n":
			if m.current < len(m.slides)-1 {
				m.current++
			}
		case "left", "backspace", "h", "p":
			if m.current > 0 {
				m.current--
			}
		case "i":
			// Cycle image rendering mode: blocks -> kitty -> iterm2 -> off.
			m.proto = m.proto.Next()
		case "q", "esc":
			if !m.backToList {
				return m, tea.Quit
			}
		}
	}
	return m, nil
}

func (m *slideViewerModel) View() string {
	if len(m.slides) == 0 {
		return "Empty Presentation"
	}

	content := m.slides[m.current]
	urls := ExtractImageURLs(content)
	hasImages := len(urls) > 0 && m.proto != ProtoOff

	// Render the slide text (images stripped) with glamour.
	textSrc := content
	if hasImages {
		textSrc = StripImages(content)
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithAutoStyle(),
		glamour.WithWordWrap(m.width-8),
	)
	var rendered string
	if err != nil {
		rendered = textSrc
	} else {
		rendered, err = r.Render(textSrc)
		if err != nil {
			rendered = textSrc
		}
	}

	// When a slide has images, shrink the text box to leave room below it.
	boxHeight := m.height - 6
	imgRows := 0
	if hasImages {
		imgRows = (m.height - 6) * 3 / 5
		boxHeight = (m.height - 6) - imgRows - 1
		if boxHeight < 3 {
			boxHeight = 3
		}
	}

	borderStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#fe8019")).
		Padding(1, 2).
		Width(m.width - 4).
		Height(boxHeight)
	slideView := borderStyle.Render(rendered)

	// Render images below the text box.
	var imgOut strings.Builder
	if hasImages {
		cols := m.width - 8
		if cols < 8 {
			cols = 8
		}
		per := imgRows
		if len(urls) > 1 {
			per = imgRows / len(urls)
		}
		if per < 3 {
			per = 3
		}
		for _, u := range urls {
			img, lerr := LoadImage(u, "")
			if lerr != nil {
				imgOut.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#888888")).
					Render(fmt.Sprintf("[image unavailable: %s]", u)) + "\n")
				continue
			}
			imgOut.WriteString(RenderImage(img, m.proto, cols, per))
		}
	}

	// Footer status bar
	footerStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#888888")).
		Bold(true)

	imgMode := ""
	if len(urls) > 0 {
		imgMode = " | i: image=" + m.proto.String()
	}
	navTips := "[left/right: prev/next | q: exit" + imgMode + "]"
	slideProgress := fmt.Sprintf("Slide %d / %d", m.current+1, len(m.slides))
	footer := fmt.Sprintf("%-50s %s", footerStyle.Render(m.title+" - "+slideProgress), footerStyle.Render(navTips))

	return slideView + "\n" + imgOut.String() + footer
}
