package mqtt

import (
	"fmt"
	"log"
	"time"

	pahomqtt "github.com/eclipse/paho.mqtt.golang"
)

// ClipHandler is called for every clip event received.
type ClipHandler func(topic string, ev *ClipEvent)

// Config holds MQTT connection settings.
type Config struct {
	BrokerURL    string // e.g. "mqtt://127.0.0.1:1883"
	ClientID     string
	Username     string
	Password     string
	TopicPattern string // e.g. "emd/+/cameras/+/clip"
	QOS          byte   // 0, 1, or 2
}

// Subscriber connects to MQTT and dispatches clip events.
type Subscriber struct {
	cfg     Config
	handler ClipHandler
	client  pahomqtt.Client
}

func NewSubscriber(cfg Config, handler ClipHandler) (*Subscriber, error) {
	if cfg.TopicPattern == "" {
		cfg.TopicPattern = "emd/+/cameras/+/clip"
	}
	if cfg.ClientID == "" {
		cfg.ClientID = "video-understand"
	}

	s := &Subscriber{cfg: cfg, handler: handler}

	opts := pahomqtt.NewClientOptions().
		AddBroker(cfg.BrokerURL).
		SetClientID(cfg.ClientID).
		SetUsername(cfg.Username).
		SetPassword(cfg.Password).
		SetAutoReconnect(true).
		SetMaxReconnectInterval(30 * time.Second).
		SetConnectionLostHandler(func(_ pahomqtt.Client, err error) {
			log.Printf("mqtt: connection lost: %v", err)
		}).
		SetOnConnectHandler(func(c pahomqtt.Client) {
			log.Printf("mqtt: connected to %s, subscribing to %s", cfg.BrokerURL, cfg.TopicPattern)
			if tok := c.Subscribe(cfg.TopicPattern, cfg.QOS, s.onMessage); tok.Wait() && tok.Error() != nil {
				log.Printf("mqtt: subscribe error: %v", tok.Error())
			}
		})

	s.client = pahomqtt.NewClient(opts)
	return s, nil
}

// Connect starts the MQTT connection. Blocks until connected or returns error.
func (s *Subscriber) Connect() error {
	tok := s.client.Connect()
	tok.Wait()
	if err := tok.Error(); err != nil {
		return fmt.Errorf("mqtt connect %s: %w", s.cfg.BrokerURL, err)
	}
	return nil
}

// Disconnect cleanly closes the connection.
func (s *Subscriber) Disconnect() {
	s.client.Disconnect(500)
}

func (s *Subscriber) onMessage(_ pahomqtt.Client, msg pahomqtt.Message) {
	ev, err := ParseClipEvent(msg.Payload())
	if err != nil {
		log.Printf("mqtt: failed to parse clip event on %s: %v", msg.Topic(), err)
		return
	}
	s.handler(msg.Topic(), ev)
}
